package server

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// TestArchitectureInvariants_NavLinksAndNoExternalAssets verifies that every
// internal navigation link in the layout resolves cleanly and that no external
// CDN script/stylesheet dependencies exist.
func TestArchitectureInvariants_NavLinksAndNoExternalAssets(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "arch-inv@example.com", "password123")
	rec := doWithCookie(srv, cookie, http.MethodGet, "/dashboard")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /dashboard = %d", rec.Code)
	}
	body := rec.Body.String()

	for _, forbidden := range []string{`src="http://`, `src="https://`, `href="http://`, `href="https://`} {
		if strings.Contains(body, forbidden) {
			t.Errorf("layout contains forbidden external asset reference %q", forbidden)
		}
	}

	navStart := strings.Index(body, `id="site-nav"`)
	navEnd := strings.Index(body, `</nav>`)
	if navStart < 0 || navEnd <= navStart {
		t.Fatalf("could not locate #site-nav in /dashboard")
	}
	navHTML := body[navStart:navEnd]
	reHref := regexp.MustCompile(`href="(/[^"]*)"`)
	matches := reHref.FindAllStringSubmatch(navHTML, -1)
	if len(matches) == 0 {
		t.Fatal("no internal nav links found")
	}

	seen := map[string]bool{}
	for _, m := range matches {
		href := m[1]
		if href == "/logout" || seen[href] {
			continue
		}
		seen[href] = true
		r := doWithCookie(srv, cookie, http.MethodGet, href)
		if r.Code == http.StatusNotFound || r.Code >= http.StatusInternalServerError {
			t.Errorf("nav link %q returned status %d", href, r.Code)
		}
	}
}

// TestArchitectureInvariants_MutatingRoutesRequireAuthAndCSRF enforces that
// state-changing endpoints reject unauthenticated callers and missing CSRF tokens.
func TestArchitectureInvariants_MutatingRoutesRequireAuthAndCSRF(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "csrf-inv@example.com", "password123")

	routes := []string{
		"/questions",
		"/snips",
		"/review/weekly-export/sync",
	}
	for _, path := range routes {
		// 1. Unauthenticated must not succeed.
		reqUnauth := httptest.NewRequest(http.MethodPost, path, strings.NewReader("a=1"))
		reqUnauth.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recUnauth := httptest.NewRecorder()
		srv.Router().ServeHTTP(recUnauth, reqUnauth)
		if recUnauth.Code == http.StatusOK {
			t.Errorf("POST %s without auth unexpectedly returned 200", path)
		}

		// 2. Authenticated without CSRF token must return 403.
		reqNoCSRF := httptest.NewRequest(http.MethodPost, path, strings.NewReader("a=1"))
		reqNoCSRF.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		reqNoCSRF.AddCookie(cookie)
		recNoCSRF := httptest.NewRecorder()
		srv.Router().ServeHTTP(recNoCSRF, reqNoCSRF)
		if recNoCSRF.Code != http.StatusForbidden {
			t.Errorf("POST %s without CSRF returned %d, want 403", path, recNoCSRF.Code)
		}
	}
}

// TestArchitectureInvariants_ReadOnlyInsightRoutesNeverCallModels verifies that
// read-only views render cleanly with no external provider configured.
func TestArchitectureInvariants_ReadOnlyInsightRoutesNeverCallModels(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "readonly-inv@example.com", "password123")

	for _, path := range []string{"/speakers", "/review/weekly-export", "/questions", "/snips"} {
		rec := doWithCookie(srv, cookie, http.MethodGet, path)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200 without external provider", path, rec.Code)
		}
	}
}
