// probe_opencode.go — OpenCode quota probe.
//
// OpenCode is bring-your-own-key: the API key comes from
// DEEPSEEK_API_KEY in the worker's environment (the same variable the
// opencode process itself inherits). There is no central OpenCode
// account to bill against, so the probe reports the DeepSeek account
// balance — the same number Hermes and Prime show when they are on
// DeepSeek too, which is correct: they share one account. No key, an
// HTTP error, or an unparseable body produce a Quota with StatusText
// instead of an error, so the worker keeps running and the dashboard
// shows why.
package worker

import (
	"os"

	"github.com/guillaumemeyer/tmon/internal/config"
)

// opencodeBalanceURL is the DeepSeek OpenAI-compatible balance endpoint.
// A var so tests can point it at a fake server.
var opencodeBalanceURL = "https://api.deepseek.com/v1"

// probeOpenCode reports the DeepSeek account balance for opencode
// sessions, so an OpenCode row gets an account-level usage line instead
// of "📊 Usage: ?".
func probeOpenCode(cfg config.Config) (Quota, error) {
	key := os.Getenv("DEEPSEEK_API_KEY")
	if key == "" {
		q := Quota{
			StatusText:   "no DEEPSEEK_API_KEY in the worker environment",
			AuthHelpText: "export DEEPSEEK_API_KEY (opencode uses DeepSeek)",
		}
		return q, nil
	}
	return fetchBalanceQuota(opencodeBalanceURL, key, "deepseek")
}
