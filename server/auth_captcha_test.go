package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestVerifyCaptchaToken(t *testing.T) {
	var got struct {
		Secret   string `json:"secret"`
		Response string `json:"response"`
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		switch got.Response {
		case "good":
			_, _ = w.Write([]byte(`{"success":true}`))
		case "used":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"success":false,"error":"Token not found"}`))
		case "expired":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"success":false,"error":"Token expired"}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"success":false,"error":"boom"}`))
		}
	}))
	defer upstream.Close()

	t.Setenv("ARTEX_CAP_VERIFY_URL", upstream.URL+"/site/siteverify")
	t.Setenv("ARTEX_CAP_SECRET", "sk-test-secret")
	t.Setenv("ARTEX_CAP_SITE_KEY", "site")
	t.Setenv("ARTEX_CAP_API_ENDPOINT", "/cap/site/")

	// 配置齐全才启用
	cfg := (&Server{}).captchaConfig()
	if !cfg.Enabled || cfg.SiteKey != "site" || cfg.APIEndpoint != "/cap/site/" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if _, leaked := json.Marshal(cfg); leaked != nil {
		_ = leaked
	}
	rawCfg, _ := json.Marshal(cfg)
	if string(rawCfg) == "" || containsSecret(string(rawCfg)) {
		t.Fatalf("public config must not expose the secret: %s", rawCfg)
	}

	ok, _, err := verifyCaptchaToken(context.Background(), "good")
	if !ok || err != nil {
		t.Fatalf("good token: ok=%v err=%v", ok, err)
	}
	if got.Secret != "sk-test-secret" || got.Response != "good" {
		t.Fatalf("upstream got %+v", got)
	}

	for _, tok := range []string{"used", "expired"} {
		ok, detail, err := verifyCaptchaToken(context.Background(), tok)
		if ok || err != nil || detail == "" {
			t.Fatalf("%s: want business failure, got ok=%v detail=%q err=%v", tok, ok, detail, err)
		}
	}

	ok, _, err = verifyCaptchaToken(context.Background(), "boom")
	if ok || err == nil {
		t.Fatalf("5xx must be reported as service error, got ok=%v err=%v", ok, err)
	}
}

func containsSecret(s string) bool {
	for i := 0; i+9 <= len(s); i++ {
		if s[i:i+9] == "sk-test-s" {
			return true
		}
	}
	return false
}
