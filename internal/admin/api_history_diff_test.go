// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jul/internal/config"
	"jul/internal/rbac"
)

func TestHistoryDeleteAuthorizationAndAudit(t *testing.T) {
	customRoles := map[string][]string{
		"rollback-only": {string(rbac.HistoryRead), string(rbac.HistoryRollback)},
	}
	principals := []rbac.PrincipalDef{
		{Name: "admin", Role: rbac.RoleAdmin, Token: rbAdminTok},
		{Name: "rollback-only", Role: "rollback-only", Token: rbRollbackOnlyTok},
	}
	pol, err := rbac.Build(true, "admin", customRoles, principals, "", timeNow())
	if err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, config.AdminConfig{HistoryDir: t.TempDir(), HistoryKeep: 50}, Deps{})
	s.UpdatePolicy(pol)
	id, metaErr, err := s.hist.snapshotWithMeta([]byte("a = 1\n"), &HistoryMetadata{})
	if err != nil || metaErr != nil {
		t.Fatalf("snapshot: %v, metadata: %v", err, metaErr)
	}
	handler := s.routes()
	request := func(token, body string) *httptest.ResponseRecorder {
		t.Helper()
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/config/history", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		handler.ServeHTTP(rr, req)
		return rr
	}
	body := `{"ids":["` + id + `"]}`
	if rr := request(rbRollbackOnlyTok, body); rr.Code != http.StatusForbidden {
		t.Fatalf("rollback-only delete: %d", rr.Code)
	}
	if _, err := s.hist.get(id); err != nil {
		t.Fatalf("forbidden request deleted snapshot: %v", err)
	}
	if rr := request(rbAdminTok, `{"ids":null}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("empty batch: %d", rr.Code)
	}
	if rr := request(rbAdminTok, `{"ids":["`+id+`","../secret"]}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid batch: %d", rr.Code)
	}
	if _, err := s.hist.get(id); err != nil {
		t.Fatalf("invalid batch deleted snapshot: %v", err)
	}
	rr := request(rbAdminTok, `{"ids":["`+id+`","20200101T000000.000Z"]}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("admin delete: %d", rr.Code)
	}
	var response struct {
		Results []struct {
			ID    string `json:"id"`
			Error string `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Results) != 2 || response.Results[0].ID != id || response.Results[0].Error != "" || response.Results[1].Error != "snapshot not found" {
		t.Fatalf("partial results: %+v", response.Results)
	}
	if _, err := s.hist.get(id); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot remains: %v", err)
	}
	events := s.audit.snapshot("history.delete", "", 0)
	if len(events) != 2 || events[0].Result != "failure" || events[1].Result != "success" || events[1].ResourceID != id {
		t.Fatalf("unexpected audit events: %+v", events)
	}
}

func TestHistoryDeleteReportsPartialFilesystemFailures(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{HistoryDir: t.TempDir(), HistoryKeep: 50}, Deps{})
	ids := make([]string, 0, 2)
	for range 2 {
		id, metaErr, err := s.hist.snapshotWithMeta([]byte("a = 1\n"), &HistoryMetadata{Reason: historyReasonRecovery})
		if err != nil || metaErr != nil {
			t.Fatalf("snapshot: %v, metadata: %v", err, metaErr)
		}
		ids = append(ids, id)
	}
	s.hist.remove = func(path string) error {
		switch filepath.Base(path) {
		case ids[0] + historyExt, ids[1] + historyMetaExt:
			return os.ErrPermission
		default:
			return os.Remove(path)
		}
	}
	body, err := json.Marshal(map[string]any{"ids": ids})
	if err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/history", strings.NewReader(string(body))))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"error":"could not delete snapshot"`) ||
		!strings.Contains(rr.Body.String(), `"error":"`+errHistoryMetadataCleanup.Error()+`"`) {
		t.Fatalf("unexpected deletion results: %d %s", rr.Code, rr.Body.String())
	}
	entries, err := s.hist.list()
	if err != nil || len(entries) != 1 || entries[0].ID != ids[0] || entries[0].Reason != historyReasonRecovery {
		t.Fatalf("history after deletion failures: %+v, %v", entries, err)
	}
}

func TestHistoryDeleteBatchUsesOneWriteRequest(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{
		HistoryDir: t.TempDir(), HistoryKeep: 100, RateLimitWritePerMin: 1,
	}, Deps{})
	ids := make([]string, 0, 70)
	for range 70 {
		id, err := s.hist.snapshot([]byte("a = 1\n"))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	body, err := json.Marshal(map[string]any{"ids": ids})
	if err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/history", strings.NewReader(string(body))))
	if rr.Code != http.StatusOK {
		t.Fatalf("batch delete: %d %s", rr.Code, rr.Body.String())
	}
	var response struct {
		Results []struct {
			Error string `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Results) != len(ids) {
		t.Fatalf("got %d results for %d ids", len(response.Results), len(ids))
	}
	for _, result := range response.Results {
		if result.Error != "" {
			t.Fatalf("unexpected batch error: %s", result.Error)
		}
	}
	entries, err := s.hist.list()
	if err != nil || len(entries) != 0 {
		t.Fatalf("history after deletion: %v, %v", entries, err)
	}
}

// historyDiffAuthzServer builds a routes() stack under RBAC with a seeded
// history snapshot, proving the N-02 contract for GET
// /api/config/history/{id}/diff: a least-privilege rollback-only role can
// preview what a rollback would change when it also holds config:raw (#645); a role that can read history but cannot
// roll back is forbidden, and the snapshot is diffed server-side against the
// running config (never a submitted candidate). It returns the handler, the
// seeded snapshot id, and the raw bytes of the running config.
func historyDiffAuthzServer(t *testing.T) (http.Handler, string, []byte) {
	t.Helper()

	currentRaw := validTOML(t, "./current", ":8080")
	current, err := config.Parse(currentRaw)
	if err != nil {
		t.Fatalf("parse current: %v", err)
	}

	customRoles := map[string][]string{
		// A rollback-only role can read history and roll back, but cannot write
		// config. config:raw additionally authorizes comparisons (#645), while
		// /api/config/diff (config:write) still locks
		// out (N-02).
		"rollback-only": {
			string(rbac.HistoryRead),
			string(rbac.HistoryReadRaw),
			string(rbac.HistoryRollback),
			string(rbac.ConfigRaw),
		},
		// history-read can read snapshots but must NOT reach the rollback diff:
		// it lacks history:rollback.
		"history-read": {
			string(rbac.HistoryRead),
			string(rbac.HistoryReadRaw),
		},
	}
	principals := []rbac.PrincipalDef{
		{Name: "admin", Role: rbac.RoleAdmin, Token: rbAdminTok},
		{Name: "rollback-only", Role: "rollback-only", Token: rbRollbackOnlyTok},
		{Name: "history-read", Role: "history-read", Token: rbHistoryReadTok},
	}
	pol, err := rbac.Build(true, "admin", customRoles, principals, "", timeNow())
	if err != nil {
		t.Fatalf("build policy: %v", err)
	}

	cfg := config.AdminConfig{HistoryDir: t.TempDir(), HistoryKeep: 50}
	deps := Deps{LoadConfig: func() (*config.Config, error) { return current, nil }}
	s := newTestServer(t, cfg, deps)
	s.UpdatePolicy(pol)

	// Seed a snapshot that differs from the running config so the diff is
	// non-empty.
	id, err := s.hist.snapshot(validTOML(t, "./snapshot", ":9090"))
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	return s.routes(), id, currentRaw
}

// TestConfigHistoryDiff_RollbackOnlyCanPreview proves N-02: the rollback-scoped
// history diff endpoint admits history:rollback (and admin) and returns a
// structured diff, while a role that can read history but not roll back is
// forbidden. An unknown id is a 404.
func TestConfigHistoryDiff_RollbackOnlyCanPreview(t *testing.T) {
	h, id, _ := historyDiffAuthzServer(t)

	cases := []struct {
		name     string
		token    string
		id       string
		wantCode int
	}{
		{"rollback_only_previews", rbRollbackOnlyTok, id, http.StatusOK},
		{"admin_previews", rbAdminTok, id, http.StatusOK},
		{"history_read_only_forbidden", rbHistoryReadTok, id, http.StatusForbidden},
		{"unknown_id_not_found", rbRollbackOnlyTok, "20200101-000000-dead", http.StatusNotFound},
		{"no_token_unauthorized", "", id, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/config/history/"+tc.id+"/diff", nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			h.ServeHTTP(rr, req)
			if rr.Code != tc.wantCode {
				t.Fatalf("code = %d, want %d (body %s)", rr.Code, tc.wantCode, rr.Body.String())
			}
			if tc.wantCode == http.StatusOK {
				var out ConfigDiff
				if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
					t.Fatalf("decode diff: %v", err)
				}
				if out.Summary == "" {
					t.Error("expected a non-empty diff summary between snapshot and running config")
				}
			}
		})
	}
}

// TestConfigHistoryDiff_IgnoresRequestBody proves the endpoint never diffs a
// submitted candidate: a GET carrying a body equal to the running config still
// diffs the STORED snapshot (which differs), so the response remains non-empty.
// A POST is rejected outright, so no candidate can be submitted at all.
func TestConfigHistoryDiff_IgnoresRequestBody(t *testing.T) {
	h, id, currentRaw := historyDiffAuthzServer(t)

	// A body identical to the running config would yield an empty diff if it
	// were used; the endpoint must ignore it and diff the stored snapshot.
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/config/history/"+id+"/diff", strings.NewReader(string(currentRaw)))
	req.Header.Set("Authorization", "Bearer "+rbRollbackOnlyTok)
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200 (%s)", rr.Code, rr.Body.String())
	}
	var out ConfigDiff
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode diff: %v", err)
	}
	if out.Summary == "" {
		t.Fatal("body was used instead of the stored snapshot: diff is empty")
	}

	// A POST cannot submit a candidate to this route.
	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/config/history/"+id+"/diff", strings.NewReader(string(currentRaw)))
	req.Header.Set("Authorization", "Bearer "+rbRollbackOnlyTok)
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST code = %d, want 405", rr.Code)
	}
}
