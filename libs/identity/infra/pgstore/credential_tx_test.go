package pgstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/domain"
)

// Fake values for the credential store tests. None is a real credential.
const (
	unitTokenHash   = "fixture-sha256-unit-token"
	unitPHCHash     = argon2idPHCPrefix + "fixture-password-hash"
	unitNextPHCHash = argon2idPHCPrefix + "fixture-next-password-hash"
	unitPlainSecret = "plaintext-password"
	unitUserName    = "Fixture User"
)

var errUnitStoreDown = errors.New("user store unavailable")

// unitNow has nanoseconds and a non-UTC zone so tests can see the truncation.
var unitNow = time.Date(2026, 12, 8, 15, 4, 5, 123456789, time.FixedZone("UTC+2", 2*60*60))

func unitInstant() time.Time { return unitNow.UTC().Truncate(time.Microsecond) }

type stubCall struct {
	sql  string
	args []any
}

// stubTx records the statements a credential method sends. The embedded nil
// Tx panics if the method calls anything else.
type stubTx struct {
	pgx.Tx
	calls   []stubCall
	row     pgx.Row
	tag     string
	execErr error
}

func (s *stubTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	s.calls = append(s.calls, stubCall{sql: sql, args: append([]any(nil), args...)})
	if s.row != nil {
		return s.row
	}
	return noRows{}
}

func (s *stubTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	s.calls = append(s.calls, stubCall{sql: sql, args: append([]any(nil), args...)})
	if s.execErr != nil {
		return pgconn.CommandTag{}, s.execErr
	}
	tag := s.tag
	if tag == "" {
		tag = "UPDATE 1"
	}
	return pgconn.NewCommandTag(tag), nil
}

func (s *stubTx) last() stubCall {
	if len(s.calls) == 0 {
		return stubCall{}
	}
	return s.calls[len(s.calls)-1]
}

type tokenRow struct{ token domain.UserToken }

func (r tokenRow) Scan(dest ...any) error {
	*dest[0].(*uuid.UUID) = r.token.ID
	*dest[1].(*uuid.UUID) = r.token.UserID
	*dest[2].(*string) = string(r.token.Purpose)
	*dest[3].(*string) = r.token.TokenHash
	*dest[4].(*time.Time) = r.token.ExpiresAt
	*dest[5].(**time.Time) = r.token.UsedAt
	*dest[6].(*time.Time) = r.token.CreatedAt
	return nil
}

type errRow struct{}

func (errRow) Scan(...any) error { return errors.New("connection reset") }

func TestClaim_OneStatementSameClock(t *testing.T) {
	t.Parallel()

	used := unitInstant()
	stored := domain.UserToken{
		ID: uuid.MustParse("00000000-0000-4000-8000-00000000c001"), UserID: lockTestUserID,
		Purpose: domain.UserTokenPasswordReset, TokenHash: unitTokenHash,
		ExpiresAt: used.Add(time.Hour), UsedAt: &used, CreatedAt: used.Add(-time.Minute),
	}
	stub := &stubTx{row: tokenRow{token: stored}}
	got, err := NewUserTokensRepo(stub).Claim(context.Background(), stub, domain.UserTokenPasswordReset, unitTokenHash, unitNow)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if len(stub.calls) != 1 {
		t.Fatalf("statements = %d, want 1", len(stub.calls))
	}
	sql := strings.Join(strings.Fields(stub.last().sql), " ")
	if strings.Contains(strings.ToLower(sql), "select") || strings.Contains(sql, unitTokenHash) {
		t.Fatal("claim SQL is not a single parameterized update")
	}
	for _, part := range []string{
		"UPDATE user_tokens", "SET used_at = $3", "purpose = $1", "token_hash = $2",
		"used_at IS NULL", "expires_at > $3", "RETURNING",
	} {
		if !strings.Contains(sql, part) {
			t.Fatalf("SQL %q missing %q", sql, part)
		}
	}
	if strings.Count(sql, "$3") != 2 {
		t.Fatalf("$3 count = %d, want 2", strings.Count(sql, "$3"))
	}
	args := stub.last().args
	if len(args) != 3 || args[0] != string(domain.UserTokenPasswordReset) || args[1] != unitTokenHash {
		t.Fatal("claim arguments are not purpose, hash, now")
	}
	at, ok := args[2].(time.Time)
	if !ok || !at.Equal(used) || at.Location() != time.UTC {
		t.Fatal("claim did not bind one microsecond UTC clock")
	}
	if got.ID != stored.ID || got.UserID != stored.UserID || got.Purpose != stored.Purpose || got.UsedAt == nil || !got.UsedAt.Equal(used) {
		t.Fatal("claimed token is not the RETURNING row")
	}
}

func TestClaim_NoRowIsInvalidCredentials(t *testing.T) {
	t.Parallel()

	stub := &stubTx{}
	got, err := NewUserTokensRepo(stub).Claim(context.Background(), stub, domain.UserTokenEmailVerification, unitTokenHash, unitNow)
	if !errors.Is(err, domain.ErrInvalidCredentials) || errors.Is(err, domain.ErrUserTokenNotFound) {
		t.Fatalf("err = %v, want only ErrInvalidCredentials", err)
	}
	if err.Error() != domain.ErrInvalidCredentials.Error() || strings.Contains(err.Error(), unitTokenHash) {
		t.Fatal("claim error is not the bare sentinel")
	}
	if got.ID != uuid.Nil || len(stub.calls) != 1 {
		t.Fatal("failed claim returned a row or ran a second statement")
	}
}

func TestClaim_DatabaseErrorIsNotTheSentinel(t *testing.T) {
	t.Parallel()

	stub := &stubTx{row: errRow{}}
	_, err := NewUserTokensRepo(stub).Claim(context.Background(), stub, domain.UserTokenPasswordReset, unitTokenHash, unitNow)
	if err == nil || errors.Is(err, domain.ErrInvalidCredentials) || strings.Contains(err.Error(), unitTokenHash) {
		t.Fatalf("err = %v, want a wrapped database error", err)
	}
	if !strings.Contains(err.Error(), "claim user token") {
		t.Fatal("database error was not wrapped")
	}
}

func TestCredentialWrites_RejectAMissingTransactionAndABadClock(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tokens := NewUserTokensRepo(&stubTx{})
	users := NewUsersRepo(&stubTx{})
	for _, tx := range []application.Tx{nil, "not a transaction"} {
		if _, err := tokens.Claim(ctx, tx, domain.UserTokenPasswordReset, unitTokenHash, unitNow); !errors.Is(err, application.ErrCredentialTxRequired) {
			t.Fatalf("Claim tx %v: err = %v", tx, err)
		}
		if err := users.SavePassword(ctx, tx, lockTestUserID, unitPHCHash, unitNow); !errors.Is(err, application.ErrCredentialTxRequired) {
			t.Fatalf("SavePassword tx %v: err = %v", tx, err)
		}
		if err := users.MarkEmailVerified(ctx, tx, lockTestUserID, unitNow); !errors.Is(err, application.ErrCredentialTxRequired) {
			t.Fatalf("MarkEmailVerified tx %v: err = %v", tx, err)
		}
	}

	other := &stubTx{}
	if _, err := tokens.Claim(ctx, other, domain.UserTokenPasswordReset, unitTokenHash, unitNow); !errors.Is(err, application.ErrCredentialTxRequired) || len(other.calls) != 0 {
		t.Fatalf("unbound Claim: err = %v, statements = %d", err, len(other.calls))
	}
	if err := users.SavePassword(ctx, other, lockTestUserID, unitPHCHash, unitNow); !errors.Is(err, application.ErrCredentialTxRequired) || len(other.calls) != 0 {
		t.Fatalf("unbound SavePassword: err = %v, statements = %d", err, len(other.calls))
	}
	if err := users.MarkEmailVerified(ctx, other, lockTestUserID, unitNow); !errors.Is(err, application.ErrCredentialTxRequired) || len(other.calls) != 0 {
		t.Fatalf("unbound MarkEmailVerified: err = %v, statements = %d", err, len(other.calls))
	}

	stub := &stubTx{}
	if _, err := NewUserTokensRepo(stub).Claim(ctx, stub, domain.UserTokenPasswordReset, unitTokenHash, time.Time{}); !errors.Is(err, domain.ErrValidation) || len(stub.calls) != 0 {
		t.Fatalf("zero now: err = %v, statements = %d", err, len(stub.calls))
	}
	if err := NewUsersRepo(stub).SavePassword(ctx, stub, lockTestUserID, unitPlainSecret, unitNow); !errors.Is(err, domain.ErrValidation) || len(stub.calls) != 0 || strings.Contains(err.Error(), unitPlainSecret) {
		t.Fatal("plaintext password was accepted or echoed")
	}
	for _, hash := range []string{argon2idPHCPrefix, argon2idPHCPrefix + "   "} {
		blank := &stubTx{}
		err := NewUsersRepo(blank).SavePassword(ctx, blank, lockTestUserID, hash, unitNow)
		if !errors.Is(err, domain.ErrValidation) || len(blank.calls) != 0 || strings.Contains(err.Error(), hash) {
			t.Fatalf("blank PHC %q: err = %v, statements = %d", hash, err, len(blank.calls))
		}
	}
	if err := NewUsersRepo(stub).SavePassword(ctx, stub, lockTestUserID, unitPHCHash, time.Time{}); !errors.Is(err, domain.ErrValidation) || len(stub.calls) != 0 {
		t.Fatalf("zero password_changed_at: err = %v, statements = %d", err, len(stub.calls))
	}
	if err := NewUsersRepo(stub).MarkEmailVerified(ctx, stub, lockTestUserID, time.Time{}); !errors.Is(err, domain.ErrValidation) || len(stub.calls) != 0 {
		t.Fatalf("zero email_verified_at: err = %v, statements = %d", err, len(stub.calls))
	}
}

func TestSavePasswordAndMarkEmailVerified_WriteTheClock(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	want := unitInstant()

	password := &stubTx{}
	if err := NewUsersRepo(password).SavePassword(ctx, password, lockTestUserID, unitPHCHash, unitNow); err != nil {
		t.Fatalf("SavePassword: %v", err)
	}
	sql := strings.Join(strings.Fields(password.last().sql), " ")
	if len(password.calls) != 1 || !strings.Contains(sql, "password_hash = $2") || !strings.Contains(sql, "password_changed_at = $3") {
		t.Fatalf("password SQL = %q", sql)
	}
	if at, ok := password.last().args[2].(time.Time); !ok || !at.Equal(want) || password.last().args[1] != unitPHCHash {
		t.Fatal("password write did not bind the hash and the truncated clock")
	}

	verified := &stubTx{}
	if err := NewUsersRepo(verified).MarkEmailVerified(ctx, verified, lockTestUserID, unitNow); err != nil {
		t.Fatalf("MarkEmailVerified: %v", err)
	}
	sql = strings.Join(strings.Fields(verified.last().sql), " ")
	if len(verified.calls) != 1 || !strings.Contains(sql, "COALESCE(email_verified_at, $2)") {
		t.Fatalf("verify SQL = %q", sql)
	}
	if at, ok := verified.last().args[1].(time.Time); !ok || !at.Equal(want) {
		t.Fatal("email verification did not bind the truncated clock")
	}

	missing := &stubTx{tag: "UPDATE 0"}
	if err := NewUsersRepo(missing).SavePassword(ctx, missing, lockTestUserID, unitPHCHash, unitNow); !errors.Is(err, domain.ErrUserNotFound) {
		t.Fatalf("missing user SavePassword: err = %v", err)
	}
	if err := NewUsersRepo(missing).MarkEmailVerified(ctx, missing, lockTestUserID, unitNow); !errors.Is(err, domain.ErrUserNotFound) {
		t.Fatalf("missing user MarkEmailVerified: err = %v", err)
	}
}

func TestUpdateName_WritesOnlyTheNameOfAnActiveUser(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stub := &stubTx{}
	if err := NewUsersRepo(stub).UpdateName(ctx, lockTestUserID, unitUserName); err != nil {
		t.Fatalf("UpdateName: %v", err)
	}
	const want = "UPDATE users SET name = $2 WHERE id = $1 AND status = $3"
	if sql := strings.Join(strings.Fields(stub.last().sql), " "); len(stub.calls) != 1 || sql != want {
		t.Fatalf("SQL = %q in %d statements, want %q", sql, len(stub.calls), want)
	}
	if args := stub.last().args; len(args) != 3 || args[0] != lockTestUserID || args[1] != unitUserName || args[2] != string(domain.UserActive) {
		t.Fatalf("arguments = %v, want id, name, active", args)
	}

	missing := &stubTx{tag: "UPDATE 0"}
	if err := NewUsersRepo(missing).UpdateName(ctx, lockTestUserID, unitUserName); !errors.Is(err, domain.ErrUserNotFound) {
		t.Fatalf("no matching user: err = %v, want ErrUserNotFound", err)
	}

	down := &stubTx{execErr: errUnitStoreDown}
	err := NewUsersRepo(down).UpdateName(ctx, lockTestUserID, unitUserName)
	if !errors.Is(err, errUnitStoreDown) || strings.Contains(err.Error(), unitUserName) {
		t.Fatalf("store failure: err = %v, want it wrapped without the name", err)
	}
}

func TestReplacePassword_ComparesTheCurrentHash(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	stub := &stubTx{}
	if err := NewUsersRepo(stub).ReplacePassword(ctx, stub, lockTestUserID, unitPHCHash, unitNextPHCHash, unitNow); err != nil {
		t.Fatalf("ReplacePassword: %v", err)
	}
	if len(stub.calls) != 1 {
		t.Fatalf("statements = %d, want 1", len(stub.calls))
	}
	sql := strings.Join(strings.Fields(stub.last().sql), " ")
	if strings.Contains(strings.ToLower(sql), "select") {
		t.Fatal("replace SQL reads before it writes")
	}
	for _, part := range []string{
		"UPDATE users", "password_hash = $2", "password_changed_at = $3",
		"id = $1", "password_hash = $4", "status = $5",
	} {
		if !strings.Contains(sql, part) {
			t.Fatalf("SQL %q missing %q", sql, part)
		}
	}
	args := stub.last().args
	if len(args) != 5 || args[0] != lockTestUserID || args[1] != unitNextPHCHash || args[3] != unitPHCHash || args[4] != string(domain.UserActive) {
		t.Fatalf("arguments = %#v", args)
	}
	at, ok := args[2].(time.Time)
	if !ok || !at.Equal(unitInstant()) || at.Location() != time.UTC {
		t.Fatal("replace did not bind one microsecond UTC clock")
	}
	if strings.Contains(sql, unitPHCHash) || strings.Contains(sql, unitNextPHCHash) {
		t.Fatal("replace SQL interpolates a hash")
	}

	missed := &stubTx{tag: "UPDATE 0"}
	err := NewUsersRepo(missed).ReplacePassword(ctx, missed, lockTestUserID, unitPHCHash, unitNextPHCHash, unitNow)
	if !errors.Is(err, application.ErrPasswordNotCurrent) || errors.Is(err, domain.ErrUserNotFound) || errors.Is(err, domain.ErrInvalidCredentials) {
		t.Fatalf("no row: err = %v, want ErrPasswordNotCurrent", err)
	}
	if strings.Contains(err.Error(), unitPHCHash) || strings.Contains(err.Error(), unitNextPHCHash) {
		t.Fatalf("error echoes a hash: %v", err)
	}

	plain := &stubTx{}
	if err := NewUsersRepo(plain).ReplacePassword(ctx, plain, lockTestUserID, unitPHCHash, unitPlainSecret, unitNow); !errors.Is(err, domain.ErrValidation) || len(plain.calls) != 0 || strings.Contains(err.Error(), unitPlainSecret) {
		t.Fatalf("plaintext new hash: err = %v, statements = %d", err, len(plain.calls))
	}
}

func TestCredentialSessions_ReusesRevokeAllByUser(t *testing.T) {
	t.Parallel()

	stub := &stubTx{}
	err := credentialSessions{tokens: NewRefreshTokensRepo(stub)}.RevokeAllByUser(context.Background(), lockTestUserID, unitNow)
	if err != nil {
		t.Fatalf("RevokeAllByUser: %v", err)
	}
	var locked, updated bool
	for _, call := range stub.calls {
		sql := strings.Join(strings.Fields(call.sql), " ")
		switch {
		case strings.Contains(sql, "pg_advisory_xact_lock"):
			locked = true
		case strings.Contains(sql, "UPDATE refresh_tokens") && strings.Contains(sql, "revoked_at IS NULL"):
			updated = true
			at, ok := call.args[1].(time.Time)
			if !ok || !at.Equal(unitInstant()) {
				t.Fatal("revocation did not truncate the clock")
			}
		}
	}
	if !locked || !updated || len(stub.calls) != 2 {
		t.Fatalf("calls = %d, lock = %t, update = %t; want RevokeAllByUser's lock and update", len(stub.calls), locked, updated)
	}
}

func TestCredentialSessions_RejectZeroTime(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	all := &stubTx{}
	err := credentialSessions{tokens: NewRefreshTokensRepo(all)}.RevokeAllByUser(ctx, lockTestUserID, time.Time{})
	if !errors.Is(err, domain.ErrValidation) || len(all.calls) != 0 {
		t.Fatalf("RevokeAllByUser: err = %v, statements = %d", err, len(all.calls))
	}
	one := &stubTx{}
	err = credentialSessions{tokens: NewRefreshTokensRepo(one)}.RevokeFamily(ctx, lockTestUserID, uuid.New(), time.Time{})
	if !errors.Is(err, domain.ErrValidation) || len(one.calls) != 0 {
		t.Fatalf("RevokeFamily: err = %v, statements = %d", err, len(one.calls))
	}
}
