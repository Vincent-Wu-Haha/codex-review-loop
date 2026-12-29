package main

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGiteaUserUsesPublicProfileBeforeToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/users/public":
			if r.Header.Get("Authorization") != "" {
				t.Error("public user lookup should not require a token")
			}
			jsonResponse(w, identity{ID: 1, Login: "public"})
		case "/api/v1/users/private":
			if r.Header.Get("Authorization") != "token fixture" {
				http.NotFound(w, r)
				return
			}
			jsonResponse(w, identity{ID: 2, Login: "private"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	g := gitea{server.URL, "fixture", server.Client()}
	for _, login := range []string{"public", "private"} {
		user, err := g.user(t.Context(), login)
		if err != nil || user.Login != login || user.ID == 0 {
			t.Fatalf("lookup %s failed: %v (%+v)", login, err, user)
		}
	}
}

func TestGiteaAddressPreservesTLSIdentity(t *testing.T) {
	fake := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.ServerName != "example.com" || r.URL.Path != "/git/api/v1/version" || r.Header.Get("Authorization") != "token fixture" {
			t.Errorf("unexpected TLS identity, request path, or authentication")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer fake.Close()
	ip, port, err := net.SplitHostPort(fake.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(fake.Certificate())
	for _, host := range []string{"example.com", "wrong.example.org"} {
		base := "https://" + net.JoinHostPort(host, port) + "/git"
		client, err := giteaHTTPClient(base, ip)
		if err != nil {
			t.Fatal(err)
		}
		client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots}
		err = request(t.Context(), client, "GET", base+"/api/v1/version", "token fixture", nil, nil)
		client.CloseIdleConnections()
		if host == "example.com" && err != nil {
			t.Fatalf("valid Gitea TLS identity rejected: %v", err)
		}
		if host != "example.com" && err == nil {
			t.Fatal("TLS accepted a certificate for a different host")
		}
	}
	if _, err := giteaHTTPClient("http://example.com", ip); err == nil {
		t.Fatal("IP override should require HTTPS")
	}
}
