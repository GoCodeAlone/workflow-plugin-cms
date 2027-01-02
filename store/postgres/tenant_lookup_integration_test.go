package postgres

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/GoCodeAlone/workflow-plugin-cms/host"
	"github.com/GoCodeAlone/workflow-plugin-cms/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The tracer records genuine PostgreSQL query starts. No mock rows,
// production override, or new connection configuration is introduced.
type tenantRouteQueryCounter struct{ calls atomic.Int64 }

func (t *tenantRouteQueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	t.calls.Add(1)
	return ctx
}

func (*tenantRouteQueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPostgresDefaultHostTenantRoutingQueryCount(t *testing.T) {
	s := isolatedPostgres(t)
	ctx := context.Background()
	// The existing fixture owns a uniquely named isolated schema. The
	// domains table mirrors the consumer schema's case-sensitive UNIQUE.
	if _, err := s.pool.Exec(ctx, `CREATE TABLE domains(
		id BIGSERIAL PRIMARY KEY,
		tenant_id BIGINT NOT NULL REFERENCES tenants(id),
		domain TEXT UNIQUE NOT NULL,
		kind TEXT NOT NULL CHECK(kind IN ('vanity','preview','subdomain')),
		subsite_label TEXT
	)`); err != nil {
		t.Fatal("isolated tenant domain fixture failed")
	}
	tenants := make([]*store.Tenant, 12)
	for i := range tenants {
		tenant := &store.Tenant{Slug: fmt.Sprintf("fixture-%02d", i)}
		if i == len(tenants)-1 {
			tenant.Slug = "PreviewTarget"
		}
		if err := s.CreateTenant(ctx, tenant); err != nil {
			t.Fatal("isolated tenant creation failed")
		}
		tenants[i] = tenant
		if err := s.CreateDomain(ctx, &store.Domain{
			TenantID: tenant.ID,
			Host:     fmt.Sprintf("fixture-%02d.example.test", i),
			Kind:     "vanity",
		}); err != nil {
			t.Fatal("isolated domain creation failed")
		}
	}
	target := tenants[len(tenants)-1]
	other := tenants[0]
	domain := &store.Domain{TenantID: target.ID, Host: "site.example.test", Kind: "vanity", SubsiteLabel: "music"}
	if err := s.CreateDomain(ctx, domain); err != nil {
		t.Fatal("isolated target domain creation failed")
	}

	counter := &tenantRouteQueryCounter{}
	cfg := s.pool.Config()
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("isolated read pool configuration failed")
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Fatal("isolated read pool failed")
	}
	server := host.New(host.Config{TenantsAdmin: NewWithPool(pool), PreviewSubdomainBase: "preview.test"})

	check := func(name string, wantID int64, wantKind, wantSubsite string, wantQueries int64) {
		t.Helper()
		counter.calls.Store(0)
		got, ok := server.ResolveTenant(ctx, name)
		if wantID == 0 {
			if ok {
				t.Errorf("unverified or missing route was served: %s", name)
			}
		} else if !ok || got.TenantID != wantID || got.Kind != wantKind || got.SubsiteLabel != wantSubsite {
			t.Errorf("incorrect tenant route for %s", name)
		}
		if actual := counter.calls.Load(); actual != wantQueries {
			t.Errorf("route query count for %s = %d; want %d", name, actual, wantQueries)
		}
	}
	check("SITE.EXAMPLE.TEST:443", target.ID, "vanity", "music", 1)
	check("missing.example.test", 0, "", "", 1)
	if _, err := s.pool.Exec(ctx, `INSERT INTO domains(tenant_id,domain,kind) VALUES($1,$2,'vanity')`, target.ID, "K.example.test"); err != nil {
		t.Fatal("isolated non-ASCII historical alias fixture failed")
	}
	check("k.example.test", 0, "", "", 1)
	check("K.example.test", 0, "", "", 0)
	check("previewtarget.preview.test", target.ID, "preview", "", 2)
	check("missing.preview.test", 0, "", "", 2)

	// A change during service lifetime must be reflected on the next
	// request; there is no stale cache.
	if err := s.DeleteDomain(ctx, target.ID, domain.ID); err != nil {
		t.Fatal("isolated target removal failed")
	}
	moved := &store.Domain{TenantID: other.ID, Host: "site.example.test", Kind: "subdomain", SubsiteLabel: "other"}
	if err := s.CreateDomain(ctx, moved); err != nil {
		t.Fatal("isolated reassignment failed")
	}
	check("site.example.test", other.ID, "subdomain", "other", 1)

	// Older/other writers may have inserted a case alias even though the
	// owning CreateDomain normalizes names. Ambiguity never selects a tenant.
	if _, err := s.pool.Exec(ctx, `INSERT INTO domains(tenant_id,domain,kind) VALUES($1,$2,'vanity')`, target.ID, "SITE.EXAMPLE.TEST"); err != nil {
		t.Fatal("isolated ambiguous historical domain fixture failed")
	}
	check("site.example.test", 0, "", "", 1)
	if _, err := s.pool.Exec(ctx, `INSERT INTO tenants(slug) VALUES($1)`, "previewtarget"); err != nil {
		t.Fatal("isolated ambiguous slug fixture failed")
	}
	check("previewtarget.preview.test", 0, "", "", 2)

	// Backend failure is not authoritative absence and must not fall through
	// to an otherwise valid preview slug. Drop only our test-owned table.
	if _, err := s.pool.Exec(ctx, `DROP TABLE domains`); err != nil {
		t.Fatal("isolated failure setup failed")
	}
	check("fixture-00.preview.test", 0, "", "", 1)
}
