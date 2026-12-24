// Command irisctl is the operator CLI for merchants, API keys and the first
// platform admin. It replaces the public bootstrap HTTP routes closed by phase
// 06 (defect D8) and reuses the identity use cases. It never logs: the secrets
// it handles, a new API key and a password_setup token, go to stdout once.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iris-gate/iris-gate/apps/api/internal/config"

	identityapp "github.com/iris-gate/iris-gate/libs/identity/application"
	identityhasher "github.com/iris-gate/iris-gate/libs/identity/infra/hasher"
	identitypg "github.com/iris-gate/iris-gate/libs/identity/infra/pgstore"
)

func main() {
	os.Exit(realMain())
}

func realMain() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Help and unknown commands never build the database pool: only commands
	// that run a use case need one.
	probe := cli{stdout: os.Stdout, stderr: os.Stderr}
	if !needsDatabase(os.Args[1:]) {
		return probe.run(ctx, os.Args[1:])
	}

	cfg, err := config.Load()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "irisctl: load config: %v\n", err)
		return exitError
	}
	pool, err := pgxpool.New(ctx, string(cfg.AppDatabaseURL))
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "irisctl: connect to the database failed")
		return exitError
	}
	defer pool.Close()

	merchants, _ := identitypg.New(pool).Repos()
	clock := identityapp.SystemClock{}
	ids := identityapp.UUIDGen{}
	issueAPIKey, err := identityapp.NewIssueAPIKeyUseCase(identityapp.IssueAPIKeyDeps{
		Tx:      identitypg.NewIssueAPIKeyTransactor(pool),
		Audit:   identitypg.NewAuditEventsRepo(pool),
		Hasher:  identityhasher.NewDefault(),
		Secrets: identityhasher.SecretGenerator{},
		Clock:   clock,
		IDs:     ids,
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "irisctl: wire issue-api-key: %v\n", err)
		return exitError
	}
	bootstrapAdmin, err := identityapp.NewBootstrapAdminUseCase(identityapp.BootstrapAdminDeps{
		Tx:     identitypg.NewBootstrapAdminTransactor(pool),
		Tokens: identityapp.RandomOpaqueTokens{},
		IDs:    ids,
		Clock:  clock,
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "irisctl: wire bootstrap-admin: %v\n", err)
		return exitError
	}
	return cli{
		createMerchant: identityapp.NewCreateMerchantUseCase(merchants, clock, ids),
		issueAPIKey:    issueAPIKey,
		revokeAPIKey: identityapp.NewRevokeAPIKeyUseCase(identityapp.RevokeAPIKeyDeps{
			Transactor: identitypg.NewAPIKeyLifecycleTransactor(pool),
			Audit:      identitypg.NewAuditEventsRepo(pool),
			IDs:        ids,
			Clock:      clock,
		}),
		bootstrapAdmin: bootstrapAdmin,
		stdout:         os.Stdout,
		stderr:         os.Stderr,
	}.run(ctx, os.Args[1:])
}

// needsDatabase reports whether args name a command that runs a use case.
func needsDatabase(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case cmdCreateMerchant, cmdIssueAPIKey, cmdRevokeAPIKey, cmdBootstrapAdmin:
		return true
	}
	return false
}
