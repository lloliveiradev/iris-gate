//go:build integration

package pgstore_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
	"github.com/iris-gate/iris-gate/libs/identity/infra/mailer"
	"github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
	"github.com/iris-gate/iris-gate/libs/shared/actor"
)

// Duplicate-invitation race (card 08.9g). The race is proved by outcome (one
// winner, one conflict, final rows), never by reading the lock table.

const (
	// parallelInvites is N of the duplicate-invitation race.
	parallelInvites = 2
	// inviteOverlapWait is how long a transaction that passed the check holds
	// its insert back for the other one to pass it too. Without the lock the
	// other passes at once and both insert; with it the wait runs out.
	inviteOverlapWait   = time.Second
	raceAcceptURLBase   = "https://app.example.test/invitations"
	raceInviteRequestID = "req-invite-race"
)

// overlappingInvites widens the window between the check and the insert, so
// the race is lost every time the pair is not locked and not only by chance.
type overlappingInvites struct {
	application.InvitationTransactor
	passed sync.WaitGroup
}

func newOverlappingInvites(pool *pgxpool.Pool) *overlappingInvites {
	o := &overlappingInvites{InvitationTransactor: pgstore.NewInvitationTransactor(pool)}
	o.passed.Add(parallelInvites)
	return o
}

func (o *overlappingInvites) InInvitationTx(ctx context.Context, fn func(context.Context, application.InvitationTx) error) error {
	return o.InvitationTransactor.InInvitationTx(ctx, func(ctx context.Context, tx application.InvitationTx) error {
		tx.Pending = overlappingCheck{InvitationPendingReader: tx.Pending, passed: &o.passed}
		return fn(ctx, tx)
	})
}

type overlappingCheck struct {
	application.InvitationPendingReader
	passed *sync.WaitGroup
}

func (c overlappingCheck) HasPendingInvitation(ctx context.Context, merchantID uuid.UUID, email string, now time.Time) (bool, error) {
	pending, err := c.InvitationPendingReader.HasPendingInvitation(ctx, merchantID, email, now)
	c.passed.Done()
	if err != nil || pending {
		return pending, err
	}
	all := make(chan struct{})
	go func() {
		c.passed.Wait()
		close(all)
	}()
	select {
	case <-all:
	case <-time.After(inviteOverlapWait):
	}
	return false, nil
}

func TestIntegration_InviteMember_ConcurrentDuplicatesCreateOneInvitation(t *testing.T) {
	tests := []struct {
		name string
		// second derives the address of the second request from the first one's.
		second func(email string) string
	}{
		{name: "same address", second: func(email string) string { return email }},
		{name: "same address in another case", second: strings.ToUpper},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := testContext(t)
			pool := newRepositoryPool(ctx, t)
			merchant := createMerchant(ctx, t, pool)
			mail := application.NewFakeMailer()
			uc, err := application.NewInviteMemberUseCase(application.InviteMemberDeps{
				Transactor:    newOverlappingInvites(pool),
				Audit:         pgstore.NewAuditEventsRepo(pool),
				Mail:          mail,
				Tokens:        application.RandomOpaqueTokens{},
				IDs:           application.UUIDGen{},
				Clock:         integrationFixedClock{now: testNow()},
				Render:        mailer.InvitationMessage,
				AcceptURLBase: raceAcceptURLBase,
				Logger:        slog.New(slog.DiscardHandler),
			})
			if err != nil {
				t.Fatalf("NewInviteMemberUseCase: %v", err)
			}
			email := uniqueEmail()
			emails := [parallelInvites]string{email, tt.second(email)}
			by := actor.Actor{Type: actor.TypeUser, ID: uuid.NewString(), RequestID: raceInviteRequestID}

			var errs [parallelInvites]error
			var wg sync.WaitGroup
			for i := range parallelInvites {
				wg.Go(func() {
					_, errs[i] = uc.Execute(ctx, application.InviteMemberInput{
						MerchantID: merchant.ID, Email: emails[i], Role: domain.RoleDeveloper, Actor: by,
					})
				})
			}
			wg.Wait()

			winners := 0
			for _, err := range errs {
				switch {
				case err == nil:
					winners++
				case !errors.Is(err, application.ErrInvitationConflict):
					t.Fatalf("loser err = %v, want ErrInvitationConflict", err)
				}
			}
			if winners != 1 {
				t.Fatalf("winners = %d, want 1", winners)
			}
			if n := countRows(ctx, t, pool, `SELECT count(*) FROM invitations
				WHERE merchant_id = $1 AND accepted_at IS NULL AND revoked_at IS NULL`, merchant.ID); n != 1 {
				t.Fatalf("pending invitations = %d, want 1", n)
			}
			if n := countRows(ctx, t, pool, `SELECT count(*) FROM audit_events WHERE merchant_id = $1`, merchant.ID); n != 1 {
				t.Fatalf("audit rows = %d, want 1", n)
			}
			if n := len(mail.Messages()); n != 1 {
				t.Fatalf("mails sent = %d, want 1", n)
			}
		})
	}
}
