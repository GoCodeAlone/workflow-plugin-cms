package postgres

import (
	"context"
	"strings"

	"github.com/GoCodeAlone/workflow-plugin-cms/store"
)

// LookupTenantDomain resolves the complete routing tuple from one SQL
// statement. Case-insensitive matches preserve existing host lookup behavior
// for DNS A-labels; more than one match is not an authoritative identity.
func (s *Store) LookupTenantDomain(ctx context.Context, host string) (store.TenantRoute, error) {
	host = strings.TrimSpace(strings.Split(host, ":")[0])
	return s.lookupTenantRoute(ctx, `
		SELECT t.id,t.slug,COALESCE(d.subsite_label,''),d.kind,d.domain
		FROM domains AS d JOIN tenants AS t ON t.id=d.tenant_id
		WHERE lower(d.domain COLLATE "C")=lower($1::text COLLATE "C")
		LIMIT 2`, host, store.ErrDomainNotFound)
}

// LookupTenantSlug resolves a preview host's slug without enumerating tenants.
func (s *Store) LookupTenantSlug(ctx context.Context, slug string) (store.TenantRoute, error) {
	slug = strings.TrimSpace(slug)
	return s.lookupTenantRoute(ctx, `
		SELECT id,slug,''::text,'preview'::text,slug
		FROM tenants WHERE lower(slug COLLATE "C")=lower($1::text COLLATE "C")
		LIMIT 2`, slug, store.ErrTenantNotFound)
}

func (s *Store) lookupTenantRoute(ctx context.Context, query, key string, notFound error) (store.TenantRoute, error) {
	// Host routing keys are DNS A-labels, not locale-dependent Unicode
	// identifiers. Refuse an unverified alias rather than treating it as
	// authoritative absence (which could permit a different preview route).
	key, valid := store.NormalizeTenantRouteKey(key)
	if !valid || s == nil || s.pool == nil {
		return store.TenantRoute{}, store.ErrTenantRouteUnverified
	}
	rows, err := s.pool.Query(ctx, query, key)
	if err != nil {
		return store.TenantRoute{}, err
	}
	defer rows.Close()

	var route store.TenantRoute
	var matched string
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return store.TenantRoute{}, err
		}
		return store.TenantRoute{}, notFound
	}
	if err := rows.Scan(&route.TenantID, &route.TenantSlug, &route.SubsiteLabel, &route.Kind, &matched); err != nil {
		return store.TenantRoute{}, err
	}
	matchedKey, valid := store.NormalizeTenantRouteKey(matched)
	if !valid || route.TenantID <= 0 || route.TenantSlug == "" || matchedKey != key {
		return store.TenantRoute{}, store.ErrTenantRouteUnverified
	}
	if rows.Next() {
		return store.TenantRoute{}, store.ErrTenantRouteUnverified
	}
	if err := rows.Err(); err != nil {
		return store.TenantRoute{}, err
	}
	return route, nil
}

var _ store.TenantRouteStore = (*Store)(nil)
