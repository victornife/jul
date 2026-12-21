// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build waf

package waf

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"jul/internal/config"
)

func TestCtlBodyLimitRaiseCannotExceedCompiledBuffers(t *testing.T) {
	const compiled = 1024
	fw := assessmentFirewall(t, config.WAFConfig{
		RequestBodyLimit:  compiled,
		ResponseBodyCheck: true,
		InlineRules: `SecRequestBodyLimitAction ProcessPartial
SecResponseBodyLimit 1024
SecResponseBodyLimitAction ProcessPartial
SecAction "id:1,phase:1,pass,nolog,ctl:requestBodyLimit=4096"
SecAction "id:2,phase:3,pass,nolog,ctl:responseBodyLimit=4096"`,
	})
	for _, tc := range []struct {
		name                  string
		reqBytes, respBytes   int
		streamReq, streamResp bool
		wantStatus            int
	}{
		{name: "at compiled limits", reqBytes: compiled, respBytes: compiled, wantStatus: http.StatusOK},
		{name: "sized request exceeds limit", reqBytes: compiled + 1, wantStatus: http.StatusBadRequest},
		{name: "streamed request exceeds limit", reqBytes: compiled + 1, streamReq: true, wantStatus: http.StatusBadRequest},
		{name: "single response write exceeds limit", respBytes: compiled + 1, wantStatus: http.StatusInternalServerError},
		{name: "successive response writes exceed limit", respBytes: compiled + 1, streamResp: true, wantStatus: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := strings.Repeat("a", tc.reqBytes)
			response := strings.Repeat("b", tc.respBytes)
			var body io.Reader = strings.NewReader(request)
			if tc.streamReq {
				body = io.MultiReader(strings.NewReader(request[:compiled]), strings.NewReader(request[compiled:]))
			}
			reached := false
			h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached = true
				if b, err := io.ReadAll(r.Body); err != nil || string(b) != request {
					t.Fatalf("origin read %d request bytes, err=%v; want %d", len(b), err, len(request))
				}
				w.Header().Set("Content-Type", "text/plain")
				if tc.streamResp {
					if _, err := io.WriteString(w, response[:compiled]); err != nil {
						t.Fatal(err)
					}
					response = response[compiled:]
				}
				_, _ = io.WriteString(w, response)
			}))
			req := httptest.NewRequest(http.MethodPost, "/", body)
			req.Header.Set("Content-Type", "text/plain")
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != tc.wantStatus || reached != (tc.reqBytes <= compiled) {
				t.Fatalf("status=%d origin reached=%v; want %d and %v", rr.Code, reached, tc.wantStatus, tc.reqBytes <= compiled)
			}
			if tc.wantStatus == http.StatusOK {
				if rr.Body.String() != response {
					t.Fatalf("response length=%d, want %d", rr.Body.Len(), len(response))
				}
			} else if rr.Body.Len() != 0 {
				t.Fatalf("refused response forwarded %d bytes", rr.Body.Len())
			}
		})
	}
}
