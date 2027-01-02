package host

import (
	"context"
	"errors"
	"testing"

	"github.com/GoCodeAlone/workflow-plugin-cms/store"
)

// This test-only compatibility wrapper intentionally hides the optional
// optimized read interface while delegating ordinary data to a real memory
// TenantAdminStore. It can inject invalid census rows/failures at the boundary.
type legacyTenantCensusFixture struct {
	store.TenantAdminStore
	tenants func(context.Context) ([]*store.Tenant, error)
	domains func(context.Context, int64) ([]*store.Domain, error)
}

func (f legacyTenantCensusFixture) ListTenants(ctx context.Context) ([]*store.Tenant, error) {
	if f.tenants != nil {
		return f.tenants(ctx)
	}
	return f.TenantAdminStore.ListTenants(ctx)
}

func (f legacyTenantCensusFixture) ListDomains(ctx context.Context, id int64) ([]*store.Domain, error) {
	if f.domains != nil {
		return f.domains(ctx, id)
	}
	return f.TenantAdminStore.ListDomains(ctx, id)
}

func TestDefaultLegacyTenantRoutingRequiresCompleteValidCensus(t *testing.T) {
	ctx := context.Background()
	memory := store.NewMemoryTenantAdminStore()
	first, second := &store.Tenant{Slug: "alpha"}, &store.Tenant{Slug: "beta"}
	if err := memory.CreateTenant(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := memory.CreateTenant(ctx, second); err != nil {
		t.Fatal(err)
	}
	const routeHost = "beta.preview.test"
	domain := &store.Domain{TenantID: first.ID, Host: routeHost, Kind: "vanity", SubsiteLabel: "music"}
	if err := memory.CreateDomain(ctx, domain); err != nil {
		t.Fatal(err)
	}
	orderedTenants := func(context.Context) ([]*store.Tenant, error) {
		return []*store.Tenant{first, second}, nil
	}

	makeHost := func(tenants func(context.Context) ([]*store.Tenant, error), domains func(context.Context, int64) ([]*store.Domain, error)) *Server {
		return New(Config{
			TenantsAdmin:         legacyTenantCensusFixture{TenantAdminStore: memory, tenants: tenants, domains: domains},
			PreviewSubdomainBase: "preview.test",
		})
	}

	var visited []int64
	good := makeHost(orderedTenants, func(ctx context.Context, id int64) ([]*store.Domain, error) {
		visited = append(visited, id)
		return memory.ListDomains(ctx, id)
	})
	if got, ok := good.ResolveTenant(ctx, "BETA.PREVIEW.TEST"); !ok || got.TenantID != first.ID || got.SubsiteLabel != "music" || got.Kind != "vanity" {
		t.Fatal("valid mixed-case exact domain did not precede preview slug")
	}
	if len(visited) != 2 || visited[0] != first.ID || visited[1] != second.ID {
		t.Fatal("legacy compatibility path failed to complete the census")
	}
	builtIn := New(Config{TenantsAdmin: memory, PreviewSubdomainBase: "preview.test"})
	if got, ok := builtIn.ResolveTenant(ctx, routeHost); !ok || got.TenantID != first.ID {
		t.Fatal("native memory lookup did not return authoritative domain")
	}

	cases := []struct {
		name    string
		tenants func(context.Context) ([]*store.Tenant, error)
		domains func(context.Context, int64) ([]*store.Domain, error)
	}{
		{
			name:    "late-backend-not-found-is-not-domain-absence",
			tenants: orderedTenants,
			domains: func(ctx context.Context, id int64) ([]*store.Domain, error) {
				if id == second.ID {
					return nil, store.ErrDomainNotFound
				}
				return memory.ListDomains(ctx, id)
			},
		},
		{
			name:    "later-duplicate",
			tenants: orderedTenants,
			domains: func(ctx context.Context, id int64) ([]*store.Domain, error) {
				if id == second.ID {
					return []*store.Domain{{ID: 99, TenantID: second.ID, Host: "BETA.PREVIEW.TEST", Kind: "vanity"}}, nil
				}
				return memory.ListDomains(ctx, id)
			},
		},
		{
			name:    "foreign-domain-row",
			tenants: orderedTenants,
			domains: func(ctx context.Context, id int64) ([]*store.Domain, error) {
				if id == second.ID {
					return []*store.Domain{{ID: 99, TenantID: first.ID, Host: "other.example.test"}}, nil
				}
				return memory.ListDomains(ctx, id)
			},
		},
		{
			name:    "nil-domain-row",
			tenants: orderedTenants,
			domains: func(ctx context.Context, id int64) ([]*store.Domain, error) {
				if id == second.ID {
					return []*store.Domain{nil}, nil
				}
				return memory.ListDomains(ctx, id)
			},
		},
		{
			name:    "nil-tenant-row",
			tenants: func(context.Context) ([]*store.Tenant, error) { return []*store.Tenant{first, nil}, nil },
		},
		{
			name:    "duplicate-tenant-row",
			tenants: func(context.Context) ([]*store.Tenant, error) { return []*store.Tenant{first, first}, nil },
		},
		{
			name:    "backend-census-failure",
			tenants: func(context.Context) ([]*store.Tenant, error) { return nil, errors.New("unavailable") },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := makeHost(tc.tenants, tc.domains)
			if _, ok := server.ResolveTenant(ctx, routeHost); ok {
				t.Fatal("unverified domain census authorized a route or preview fallback")
			}
		})
	}
}

func TestDefaultTenantRoutingASCIIParityAndPreviewAbsence(t *testing.T) {
	ctx := context.Background()
	memory := store.NewMemoryTenantAdminStore()
	tenant := &store.Tenant{Slug: "preview"}
	if err := memory.CreateTenant(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	legacy := New(Config{
		TenantsAdmin: legacyTenantCensusFixture{
			TenantAdminStore: memory,
			domains: func(context.Context, int64) ([]*store.Domain, error) {
				// Kelvin sign folds to ASCII K in Go EqualFold, but is not a
				// canonical DNS A-label; it cannot be an alternate route.
				return []*store.Domain{{ID: 99, TenantID: tenant.ID, Host: "K.example.test", Kind: "vanity"}}, nil
			},
		},
		PreviewSubdomainBase: "preview.test",
	})
	for _, host := range []string{"k.example.test", "K.example.test"} {
		if _, ok := legacy.ResolveTenant(ctx, host); ok {
			t.Fatal("non-ASCII historical alias authorized a DNS route")
		}
	}
	if got, ok := legacy.ResolveTenant(ctx, "preview.preview.test"); !ok || got.TenantID != tenant.ID || got.Kind != "preview" {
		t.Fatal("complete zero-match domain census did not permit legitimate preview route")
	}
}
