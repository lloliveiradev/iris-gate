package pgstore

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// MerchantQueryer is the minimal query interface PlatformMerchantsLister
// requires, satisfied by *pgxpool.Pool, *pgx.Conn, pgx.Tx and DBTX. Keeping it
// to Query allows a pool running as the SELECT-only iris_platform role to back
// the adapter.
type MerchantQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

var _ application.PlatformMerchantLister = (*PlatformMerchantsLister)(nil)

// likeMetaEscaper escapes \, % and _ for ILIKE ... ESCAPE '\'.
var likeMetaEscaper = strings.NewReplacer(
	`\`, `\\`,
	`%`, `\%`,
	`_`, `\_`,
)

const (
	listPlatformMerchantsSQL = `SELECT ` + merchantColumns + ` FROM merchants
		WHERE ($1::text = '' OR status = $1::text)
		  AND ($2::text = '' OR legal_name ILIKE $2::text ESCAPE '\')
		ORDER BY created_at DESC, id DESC
		LIMIT $3`

	listPlatformMerchantsAfterSQL = `SELECT ` + merchantColumns + ` FROM merchants
		WHERE ($1::text = '' OR status = $1::text)
		  AND ($2::text = '' OR legal_name ILIKE $2::text ESCAPE '\')
		  AND (created_at, id) < ($3, $4)
		ORDER BY created_at DESC, id DESC
		LIMIT $5`
)

// PlatformMerchantsLister implements application.PlatformMerchantLister on the
// merchants table using a plain SELECT with no locks, writes or temp objects.
type PlatformMerchantsLister struct {
	db MerchantQueryer
}

// NewPlatformMerchantsLister returns a PlatformMerchantsLister backed by db.
func NewPlatformMerchantsLister(db MerchantQueryer) *PlatformMerchantsLister {
	return &PlatformMerchantsLister{db: db}
}

// List implements application.PlatformMerchantLister.List.
func (l *PlatformMerchantsLister) List(
	ctx context.Context,
	filter application.PlatformMerchantFilter,
) ([]domain.Merchant, error) {
	pattern := merchantLikePattern(filter.Query)

	var (
		rows pgx.Rows
		err  error
	)
	if filter.After != nil {
		rows, err = l.db.Query(
			ctx,
			listPlatformMerchantsAfterSQL,
			string(filter.Status),
			pattern,
			filter.After.CreatedAt.UTC(),
			filter.After.ID,
			filter.FetchLimit(),
		)
	} else {
		rows, err = l.db.Query(
			ctx,
			listPlatformMerchantsSQL,
			string(filter.Status),
			pattern,
			filter.FetchLimit(),
		)
	}
	if err != nil {
		return nil, fmt.Errorf("query platform merchants: %w", err)
	}

	merchants, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Merchant, error) {
		m, err := scanMerchant(row)
		if err != nil {
			return domain.Merchant{}, err
		}
		m.CreatedAt = m.CreatedAt.UTC()
		m.UpdatedAt = m.UpdatedAt.UTC()
		if m.ApprovedAt != nil {
			utc := m.ApprovedAt.UTC()
			m.ApprovedAt = &utc
		}
		return m, nil
	})
	if err != nil {
		return nil, fmt.Errorf("collect platform merchants: %w", err)
	}
	if merchants == nil {
		return []domain.Merchant{}, nil
	}
	return merchants, nil
}

func merchantLikePattern(query string) string {
	if query == "" {
		return ""
	}
	return "%" + likeMetaEscaper.Replace(query) + "%"
}
