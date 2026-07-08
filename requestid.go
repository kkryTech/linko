package main

import (
	"crypto/rand"
	"net/http"
)

const requestIdHeader = "X-Request-ID"

func requestId(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqId := r.Header.Get(requestIdHeader)
		if reqId == "" {
			reqId = rand.Text()
		}
		w.Header().Set(requestIdHeader, reqId)
		next.ServeHTTP(w, r)
	})
}
