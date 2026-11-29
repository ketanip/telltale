package sourcemaps_test

import (
	"strings"
	"testing"

	"github.com/ketanip/telltale/internal/modules/sourcemaps"
)

// TestQueryPlans checks that every lookup on the symbolication path and the clean-up uses its index
// (schema spec section 17): no SCAN of sourcemap_files or artifact_bundles.
func TestQueryPlans(t *testing.T) {
	en := newEnv(t, sourcemaps.Options{})
	en.storeBundle(t, fixtureBundle(t), "web-app@1.0.0", "web-app")
	id := make([]byte, 16)
	sum := make([]byte, 20)
	cases := map[string]struct {
		q    string
		args []any
		want []string
	}{
		"by debug id": {`SELECT f.id, f.url, f.kind, f.sha1, f.headers FROM sourcemap_files f
			WHERE f.debug_id = ? AND f.kind IN ('source_map', 'index_source_map')
			  AND EXISTS (SELECT 1 FROM artifact_bundle_projects bp WHERE bp.project_id = ? AND bp.bundle_id = f.bundle_id)
			ORDER BY f.id DESC LIMIT 1`, []any{id, 1}, []string{"sourcemap_files_debug_id", "artifact_bundle_projects_bundle"}},
		"by release url": {`SELECT f.id, f.url, f.kind, f.sha1, f.headers FROM sourcemap_files f
			WHERE f.release = ? AND f.release <> '' AND f.dist = ? AND f.url = ?
			  AND (f.bundle_id IS NULL OR EXISTS (SELECT 1 FROM artifact_bundle_projects bp
			       WHERE bp.project_id = ? AND bp.bundle_id = f.bundle_id))
			ORDER BY f.id DESC LIMIT 1`, []any{"web-app@1.0.0", "", "~/app.min.js", 1}, []string{"sourcemap_files_release_url"}},
		"presence": {`SELECT EXISTS (SELECT 1 FROM artifact_bundle_projects WHERE project_id = ?)
			OR EXISTS (SELECT 1 FROM sourcemap_files WHERE bundle_id IS NULL)`, []any{1}, []string{"sourcemap_files_bundle"}},
		"bundle exists": {`SELECT id FROM artifact_bundles WHERE checksum = ? AND release = ? AND dist = ?`,
			[]any{sum, "", ""}, []string{"artifact_bundles_checksum"}},
		"blob referenced": {`SELECT 1 FROM sourcemap_files WHERE sha1 = ? LIMIT 1`, []any{sum}, []string{"sourcemap_files_sha1"}},
		"retention": {`SELECT id FROM artifact_bundles WHERE created_at < ? ORDER BY created_at LIMIT 200`, []any{0},
			[]string{"artifact_bundles_created"}},
		"release files list": {`SELECT id FROM sourcemap_files WHERE release = ? AND release <> '' AND bundle_id IS NULL ORDER BY id LIMIT 1000`,
			[]any{"web-app@1.0.0"}, []string{"SEARCH sourcemap_files USING INDEX sourcemap_files_"}},
	}
	for name, c := range cases {
		rows, err := en.db.Read().QueryContext(bg(), "EXPLAIN QUERY PLAN "+c.q, c.args...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		all := strings.Join(plan, " | ")
		for _, w := range c.want {
			if !strings.Contains(all, w) {
				t.Errorf("%s: plan %q does not use %s", name, all, w)
			}
		}
		for _, p := range plan {
			if strings.HasPrefix(p, "SCAN ") && p != "SCAN CONSTANT ROW" {
				t.Errorf("%s: full scan: %q", name, all)
			}
		}
		t.Logf("%s: %s", name, all)
	}
}
