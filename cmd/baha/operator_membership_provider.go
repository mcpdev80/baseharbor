package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mcpdev80/baseharbor/internal/database"
	"github.com/mcpdev80/baseharbor/internal/identity"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	"github.com/mcpdev80/baseharbor/internal/tenancy"
)

const operatorDatabaseURLEnv = "BASEHARBOR_API_DATABASE_URL"

type cliOperatorMembershipProvider struct {
	databaseURL string
	once        sync.Once
	pool        *pgxpool.Pool
	resolver    *database.IdentityTenantResolver
	err         error
}

func newCLIOperatorMembershipProvider() *cliOperatorMembershipProvider {
	return &cliOperatorMembershipProvider{databaseURL: strings.TrimSpace(os.Getenv(operatorDatabaseURLEnv))}
}

func (p *cliOperatorMembershipProvider) ResolveClaimMembership(ctx context.Context, principal *identity.Principal) ([]tenancy.Membership, error) {
	if p.databaseURL == "" {
		return resolveManagedLocalClaimMembership(ctx, principal)
	}
	p.once.Do(func() {
		p.pool, p.err = database.Open(ctx, database.Config{DSN: p.databaseURL, ConnectTimeout: 10 * time.Second})
		if p.err == nil {
			p.resolver = database.NewIdentityTenantResolver(p.pool)
		}
	})
	if p.err != nil {
		return nil, p.err
	}
	return p.resolver.ResolveClaimMembership(ctx, principal)
}

func resolveManagedLocalClaimMembership(ctx context.Context, principal *identity.Principal) ([]tenancy.Membership, error) {
	targetName, environment := operatorauth.MembershipBoundary(ctx)
	transport, _ := ctx.Value(localInvocationKey{}).(string)
	if (transport != "cli" && transport != "stdio") || targetName == "" || environment == "" || principal == nil || !principal.IssuerVerified {
		return nil, database.ErrMissingDSN
	}
	cfg, found, err := resolveStoredOperatorAuthBoundary(targetName, environment)
	if err != nil || !found || cfg.Provider != "managed-keycloak" || cfg.Issuer != principal.Issuer ||
		!slices.Contains(principal.Audience, cfg.ClientID) {
		return nil, database.ErrMissingDSN
	}

	ctx, cancel := context.WithTimeout(withTargetOverride(ctx, targetName), 15*time.Second)
	defer cancel()
	target, err := effectiveTarget(ctx)
	if err != nil || target.Name != targetName {
		return nil, database.ErrMissingDSN
	}
	root, err := targetRuntimeStateRoot(target)
	if err != nil || inspectLocalBootstrapRoot(root) != nil {
		return nil, database.ErrMissingDSN
	}
	files, err := initialOperatorLocalCoreFiles(ctx, target)
	if err != nil {
		return nil, database.ErrMissingDSN
	}
	provider, err := detectRuntimeForTarget(ctx, target)
	if err != nil || !localRuntimeEngine(provider) || verifyLocalRuntimeBinding(ctx, target, provider) != nil {
		return nil, database.ErrMissingDSN
	}
	dsn, err := locallyOwnedCorePostgresDSN(files)
	if err != nil {
		return nil, err
	}
	pool, err := database.Open(ctx, database.Config{DSN: dsn, ConnectTimeout: 10 * time.Second})
	if err != nil {
		return nil, errors.New("managed local Core membership database is unavailable")
	}
	defer pool.Close()
	return database.NewIdentityTenantResolver(pool).ResolveClaimMembership(ctx, principal)
}

func (p *cliOperatorMembershipProvider) Close() {
	if p != nil && p.pool != nil {
		p.pool.Close()
	}
}

var _ operatorauth.MembershipProvider = (*cliOperatorMembershipProvider)(nil)
