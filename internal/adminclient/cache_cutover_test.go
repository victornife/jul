// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"testing"

	"jul/internal/adminapi"
)

func TestPreparedCacheCutoverOption(t *testing.T) {
	c := &Client{}
	for _, mode := range []string{"retain", "invalidate"} {
		p, err := c.PrepareApply([]byte("#same bytes"), "base", "hot", "cutover-key", false, mode)
		if err != nil {
			t.Fatal(err)
		}
		if p.Query.Get("cache_cutover") != mode || string(p.Body) != "#same bytes" {
			t.Fatalf("lost override/body: %+v", p)
		}
		rb, err := c.PrepareRollback("snap", "base", "cutover-key", false, mode)
		if err != nil {
			t.Fatal(err)
		}
		var request map[string]string
		if err := json.Unmarshal(rb.Body, &request); err != nil {
			t.Fatal(err)
		}
		if request["cache_cutover"] != mode {
			t.Fatalf("rollback=%s", rb.Body)
		}
	}
	if _, err := c.PrepareApply(nil, "base", "stage_restart", "cutover-key", false, "retain"); err == nil {
		t.Fatal("staged ephemeral override accepted")
	}
	if _, err := c.PrepareApply(nil, "base", "hot", "cutover-key", false, "bad"); err == nil {
		t.Fatal("invalid mode accepted")
	}
	if _, err := c.PrepareRollback("snap", "base", "cutover-key", false, "bad"); err == nil {
		t.Fatal("invalid rollback mode accepted")
	}
}

func TestDiagnosisBoundHistoryAndRollback(t *testing.T) {
	review := adminapi.HistoryDiagnosisReview{
		ServingVersion: "ev1:serving", BootID: "boot-1", Generation: 7, Authority: "managed",
	}
	c, err := New(Config{Endpoint: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	var gotPath string
	var gotQuery url.Values
	c.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotPath, gotQuery = r.URL.Path, r.URL.Query()
		return jsonResp(http.StatusOK, `{}`), nil
	})}
	if _, err := c.HistoryDiffForDiagnosis(context.Background(), "revision-1", review, "base-1", "retain"); err != nil {
		t.Fatal(err)
	}
	wantQuery := url.Values{
		"cache_cutover": {"retain"}, "diagnosis_serving_version": {"ev1:serving"},
		"diagnosis_boot_id": {"boot-1"}, "diagnosis_generation": {"7"},
		"diagnosis_authority": {"managed"}, "diagnosis_base_version": {"base-1"},
	}
	if gotPath != "/api/v1/config/history/revision-1/diff" || !reflect.DeepEqual(gotQuery, wantQuery) {
		t.Fatalf("preview path=%q query=%v", gotPath, gotQuery)
	}
	prepared, err := c.PrepareRollbackForDiagnosis("revision-1", "base-1", "rollback-key", true, review, "invalidate")
	if err != nil {
		t.Fatal(err)
	}
	var body rollbackRequest
	if err := json.Unmarshal(prepared.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body.ID != "revision-1" || body.BaseVersion != "base-1" || body.CacheCutover != "invalidate" ||
		body.DiagnosisReview == nil || *body.DiagnosisReview != review || prepared.Query.Get("confirm_admin") != "true" {
		t.Fatalf("rollback body=%+v query=%v", body, prepared.Query)
	}
	for _, invalid := range []adminapi.HistoryDiagnosisReview{
		{BootID: "boot-1", Generation: 7, Authority: "managed"},
		{ServingVersion: "ev1:serving", Generation: 7, Authority: "managed"},
		{ServingVersion: "ev1:serving", BootID: "boot-1", Authority: "managed"},
		{ServingVersion: "ev1:serving", BootID: "boot-1", Generation: 7, Authority: "file_owned"},
	} {
		if _, err := c.HistoryDiffForDiagnosis(context.Background(), "revision-1", invalid, "base-1"); err == nil {
			t.Fatalf("preview accepted invalid review: %+v", invalid)
		}
		if _, err := c.PrepareRollbackForDiagnosis("revision-1", "base-1", "rollback-key", false, invalid); err == nil {
			t.Fatalf("rollback accepted invalid review: %+v", invalid)
		}
	}
	if _, err := c.HistoryDiffForDiagnosis(context.Background(), "revision-1", review, " "); err == nil {
		t.Fatal("preview accepted an empty reviewed base")
	}
	if _, err := c.HistoryDiffForDiagnosis(context.Background(), "revision-1", review, "base-1", "invalid"); err == nil {
		t.Fatal("preview accepted an invalid cutover")
	}
}
