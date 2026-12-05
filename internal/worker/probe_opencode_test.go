package worker

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/guillaumemeyer/tmon/internal/agent"
	"github.com/guillaumemeyer/tmon/internal/config"
)

func TestProbeOpenCodeBalance(t *testing.T) {
	oldURL := opencodeBalanceURL
	t.Cleanup(func() { opencodeBalanceURL = oldURL })
	t.Setenv("DEEPSEEK_API_KEY", "sk-test-789")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/balance" {
			t.Errorf("path = %q, want /user/balance", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-test-789" {
			t.Errorf("Authorization = %q", got)
		}
		fmt.Fprint(w, `{"is_available": true, "balance_infos": [{"currency": "USD", "total_balance": "63.67"}]}`)
	}))
	defer srv.Close()
	opencodeBalanceURL = srv.URL

	q, err := probeOpenCode(config.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	if q.Label != "DeepSeek balance" || q.Balance != 63.67 || q.Currency != "$" {
		t.Errorf("quota = %+v, want DeepSeek balance $63.67", q)
	}
	want := []agent.QuotaWindow{{Pct: 0, Label: "DeepSeek balance", Balance: 63.67, Currency: "$"}}
	if !reflect.DeepEqual(q.Windows, want) {
		t.Errorf("windows = %+v, want %+v", q.Windows, want)
	}
}

func TestProbeOpenCodeNoKey(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "")
	q, err := probeOpenCode(config.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	if q.Pct != 0 || q.StatusText == "" || q.AuthHelpText == "" {
		t.Errorf("quota = %+v, want status + auth help without a key", q)
	}
}

func TestProbeOpenCodeHTTPError(t *testing.T) {
	oldURL := opencodeBalanceURL
	t.Cleanup(func() { opencodeBalanceURL = oldURL })
	t.Setenv("DEEPSEEK_API_KEY", "sk-test-789")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	opencodeBalanceURL = srv.URL

	q, err := probeOpenCode(config.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	if q.Pct != 0 || q.StatusText == "" {
		t.Errorf("quota = %+v, want a status text on HTTP error", q)
	}
}
