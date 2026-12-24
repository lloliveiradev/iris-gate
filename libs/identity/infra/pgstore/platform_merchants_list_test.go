package pgstore_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

// Compile-time checks that *pgxpool.Pool satisfies the minimal query interface
// and PlatformMerchantsLister satisfies the application port.
var (
	_ pgstore.MerchantQueryer            = (*pgxpool.Pool)(nil)
	_ application.PlatformMerchantLister = (*pgstore.PlatformMerchantsLister)(nil)
)

// platformMerchantListQueryStub implements only pgstore.MerchantQueryer to
// verify the adapter never needs Exec or QueryRow.
type platformMerchantListQueryStub struct {
	sql  string
	args []any
	err  error
}

func (s *platformMerchantListQueryStub) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	s.sql = sql
	s.args = args
	return nil, s.err
}

func platformMerchantListAssertReadOnlySQL(t *testing.T, sql string) {
	t.Helper()
	upperSQL := strings.ToUpper(sql)
	for _, forbidden := range []string{"FOR UPDATE", "FOR SHARE", "INSERT ", "UPDATE ", "DELETE ", "CREATE TEMP"} {
		if strings.Contains(upperSQL, forbidden) {
			t.Errorf("unexpected %q in SQL: %s", forbidden, sql)
		}
	}
}

func TestPlatformMerchantsLister_QueryShapeAndEscaping(t *testing.T) {
	t.Parallel()

	stopErr := errors.New("stop after recording")
	cursorID := uuid.New()
	cursorAt := time.Date(2026, 12, 24, 15, 0, 0, 123456000, time.FixedZone("BRT", -3*3600))

	t.Run("no filters and no cursor", func(t *testing.T) {
		t.Parallel()
		stub := &platformMerchantListQueryStub{err: stopErr}
		lister := pgstore.NewPlatformMerchantsLister(stub)
		_, err := lister.List(t.Context(), application.PlatformMerchantFilter{PeekNext: true})
		if !errors.Is(err, stopErr) {
			t.Fatalf("err = %v, want stopErr", err)
		}
		platformMerchantListAssertReadOnlySQL(t, stub.sql)
		if strings.Contains(stub.sql, "(created_at, id) <") {
			t.Errorf("unexpected cursor predicate in SQL: %s", stub.sql)
		}
		if !strings.Contains(stub.sql, "ORDER BY created_at DESC, id DESC") {
			t.Errorf("missing deterministic ordering in SQL: %s", stub.sql)
		}
		if len(stub.args) != 3 || stub.args[0] != "" || stub.args[1] != "" || stub.args[2] != application.DefaultPlatformMerchantListLimit+1 {
			t.Fatalf("args = %#v, want [\"\", \"\", %d]", stub.args, application.DefaultPlatformMerchantListLimit+1)
		}
	})

	t.Run("status and escaped query without cursor", func(t *testing.T) {
		t.Parallel()
		stub := &platformMerchantListQueryStub{err: stopErr}
		lister := pgstore.NewPlatformMerchantsLister(stub)
		rawQuery := `a_b%c\d`
		_, err := lister.List(t.Context(), application.PlatformMerchantFilter{
			Status:   domain.MerchantActive,
			Query:    rawQuery,
			Limit:    10,
			PeekNext: true,
		})
		if !errors.Is(err, stopErr) {
			t.Fatalf("err = %v, want stopErr", err)
		}
		if strings.Contains(stub.sql, rawQuery) {
			t.Errorf("query must be bound as parameter, never interpolated in SQL: %s", stub.sql)
		}
		if !strings.Contains(stub.sql, `legal_name ILIKE $2::text ESCAPE '\'`) {
			t.Errorf("missing ILIKE ESCAPE clause in SQL: %s", stub.sql)
		}
		wantPattern := `%a\_b\%c\\d%`
		if len(stub.args) != 3 || stub.args[0] != "active" || stub.args[1] != wantPattern || stub.args[2] != 11 {
			t.Fatalf("args = %#v, want [\"active\", %q, 11]", stub.args, wantPattern)
		}
	})

	t.Run("with cursor normalizes timestamp to UTC", func(t *testing.T) {
		t.Parallel()
		stub := &platformMerchantListQueryStub{err: stopErr}
		lister := pgstore.NewPlatformMerchantsLister(stub)
		_, err := lister.List(t.Context(), application.PlatformMerchantFilter{
			After:    &application.MerchantCursor{CreatedAt: cursorAt, ID: cursorID},
			Limit:    application.MaxPlatformMerchantListLimit,
			PeekNext: true,
		})
		if !errors.Is(err, stopErr) {
			t.Fatalf("err = %v, want stopErr", err)
		}
		platformMerchantListAssertReadOnlySQL(t, stub.sql)
		if !strings.Contains(stub.sql, "(created_at, id) < ($3, $4)") {
			t.Errorf("missing cursor predicate in SQL: %s", stub.sql)
		}
		if len(stub.args) != 5 {
			t.Fatalf("args len = %d, want 5 (%#v)", len(stub.args), stub.args)
		}
		gotAt, ok := stub.args[2].(time.Time)
		if !ok || !gotAt.Equal(cursorAt.UTC()) || gotAt.Location() != time.UTC {
			t.Fatalf("cursor time arg = %#v, want %v UTC", stub.args[2], cursorAt.UTC())
		}
		if stub.args[3] != cursorID || stub.args[4] != application.MaxPlatformMerchantListLimit+1 {
			t.Fatalf("args = %#v", stub.args)
		}
	})
}
