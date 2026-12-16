package auth

import (
	"context"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// LoopbackRoute is one path a loopback listener accepts. A provider that gets
// two redirects on the same port (Kiro's Microsoft sign-in does) registers both
// here instead of building its own server.
type LoopbackRoute struct {
	Path     string
	Title    string
	Callback func(context.Context, string) error
}

// ServeLoopback owns the HTTP transport on an already-bound loopback listener.
// Provider callbacks receive protocol input only; errors preserve the 400 contract.
func ServeLoopback(ln net.Listener, path, title string, callback func(context.Context, string) error) {
	ServeLoopbackRoutes(ln, []LoopbackRoute{{Path: path, Title: title, Callback: callback}})
}

// ServeLoopbackRoutes is ServeLoopback for a listener that answers more than
// one path. One listener can only be served once, so the routes share it.
func ServeLoopbackRoutes(ln net.Listener, routes []LoopbackRoute) {
	mux := http.NewServeMux()
	for _, route := range routes {
		mux.HandleFunc(route.Path, loopbackHandler(route.Title, route.Callback))
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(ln) }()
}

// maxLoopbackBody caps the form body a loopback callback may carry. The
// DevEco callback posts a tempToken of ~1 KiB; 64 KiB leaves room for any
// provider's form without letting a local page pin memory.
const maxLoopbackBody = 64 << 10

func loopbackHandler(title string, callback func(context.Context, string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rawURL, err := loopbackCallbackURL(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := callback(r.Context(), rawURL); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, fmt.Sprintf(`<!doctype html><meta charset="utf-8"><title>%s login</title><p>Login complete. You can close this tab.</p>`, html.EscapeString(title)))
	}
}

// loopbackCallbackURL builds the URL a provider callback sees. A redirect
// carries the login result in the query string, but DevEco's authorization
// page submits it as a POST form (application/x-www-form-urlencoded) instead.
// Fold the form fields into the query so every provider parses one URL shape.
func loopbackCallbackURL(r *http.Request) (string, error) {
	u := *r.URL
	if r.Method != http.MethodPost {
		return u.String(), nil
	}
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "" && mediaType != "application/x-www-form-urlencoded" {
		return u.String(), nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxLoopbackBody))
	if err != nil {
		return "", fmt.Errorf("read callback body: %w", err)
	}
	values, err := url.ParseQuery(strings.TrimSpace(string(body)))
	if err != nil {
		return "", fmt.Errorf("parse callback form: %w", err)
	}
	if len(values) == 0 {
		return u.String(), nil
	}
	merged := u.Query()
	for key, list := range values {
		merged[key] = list
	}
	u.RawQuery = merged.Encode()
	return u.String(), nil
}
