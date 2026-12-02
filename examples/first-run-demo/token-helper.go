// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:19092", "loopback address")
	origin := flag.String("origin", "http://127.0.0.1:19091", "permitted browser origin")
	tokenFile := flag.String("token-file", "", "private token file")
	flag.Parse()
	if *tokenFile == "" {
		fmt.Fprintln(os.Stderr, "token-file is required")
		os.Exit(2)
	}

	server := &http.Server{Addr: *listen, Handler: tokenHandler(*tokenFile, *origin)}
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func tokenHandler(tokenFile, allowedOrigin string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/token" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		origin := r.Header.Get("Origin")
		if origin != allowedOrigin &&
			(origin != "" || r.Header.Get("Sec-Fetch-Mode") != "navigate" || r.Header.Get("Sec-Fetch-Dest") != "document") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		token, err := os.Open(tokenFile)
		if err != nil {
			http.Error(w, "token unavailable", http.StatusServiceUnavailable)
			return
		}
		defer token.Close()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Vary", "Origin")
		if origin == allowedOrigin {
			w.Header().Set("Access-Control-Allow-Origin", allowedOrigin)
		}
		if _, err := io.Copy(w, io.LimitReader(token, 256)); err != nil {
			return
		}
	})
}
