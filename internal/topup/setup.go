// Package topup wires up x402 credit auto-top-up from the user's existing
// hpphub login, so enabling it is a single command instead of hand-editing
// several config files.
//
// It configures only the *local* pieces (policy + openclaw bridge registration
// + optional auto-top-up task). The one-time on-chain wallet steps (payment key,
// Safe, allowance) can't be a single command and are printed as guidance.
package topup

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/hpp-io/hpphub-cli/internal/config"
)

const (
	bridgePackage       = "@hpp-io/x402-mcp-bridge"
	delegateKeychainURI = "keychain://hpp-x402/delegate-default"
	apiKeySource        = "file:~/.hpphub/config.json#api_key"

	// HPP Sepolia defaults (override via flags for other networks).
	defaultAllowanceModule = "0x3CcE72483929e0517Dafc8fD192547B3B65f9b07"
	defaultUSDCe           = "0x401eCb1D350407f13ba348573E5630B83638E30D"
	defaultRPC             = "https://sepolia.hpp.io"
	defaultNetwork         = "eip155:181228"

	defaultMaxPerCall = "5000000" // 5 USDC.e (6 decimals)
	defaultCooldownMs = 300000
)

// Options for `hpphub topup setup`.
type Options struct {
	HubURL         string
	Safe           string
	ResourceServer string
	RPC            string
	Network        string
	USDCe          string
	AllowanceMod   string
	EnableAuto     bool
	Watermark      float64
	Target         float64
	DryRun         bool
}

// Setup configures credit auto-top-up. See package doc.
func Setup(o Options) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if !cfg.IsLoggedIn() {
		return fmt.Errorf("not logged in — run 'hpphub login' first")
	}

	hub := o.HubURL
	if hub == "" {
		hub = cfg.GetHubURL()
	}
	u, perr := url.Parse(hub)
	if perr != nil || u.Host == "" {
		return fmt.Errorf("invalid hub url: %q", hub)
	}
	host := strings.ToLower(u.Host)
	rpc := orDefault(o.RPC, defaultRPC)
	network := orDefault(o.Network, defaultNetwork)

	home, _ := os.UserHomeDir()

	// --- policy.json: host entry (auth header auto from login) ---
	policyPath := policyFilePath(home)
	policy := readJSONMap(policyPath)
	hostEntry := map[string]any{
		"headers": map[string]any{"X-Api-Key": apiKeySource},
		"limits": map[string]any{
			"requireHttps":     !isLocal(host),
			"maxPerCallAtomic": defaultMaxPerCall,
			"cooldownMs":       defaultCooldownMs,
		},
	}
	policy[host] = hostEntry
	if _, ok := policy["_defaults"]; !ok {
		policy["_defaults"] = map[string]any{
			"allowUnlisted": false,
			"limits":        map[string]any{"requireHttps": true, "maxPerCallAtomic": "1000000"},
		}
	}

	// --- openclaw.json: register/merge the bridge (reuse existing env) ---
	ocPath := filepath.Join(home, ".openclaw", "openclaw.json")
	oc := readJSONMap(ocPath)
	servers := childMap(childMap(oc, "mcp"), "servers")
	existing, _ := servers["hpp-x402"].(map[string]any)
	existingEnv := map[string]any{}
	if existing != nil {
		if e, ok := existing["env"].(map[string]any); ok {
			existingEnv = e
		}
	}
	reuse := func(k, def string) string {
		if v, ok := existingEnv[k].(string); ok && v != "" {
			return v
		}
		return def
	}
	safe := orDefault(o.Safe, reuse("SAFE_ADDRESS", ""))
	resourceServer := orDefault(o.ResourceServer, reuse("RESOURCE_SERVER_URL", ""))

	command := "npx"
	var args any = []any{"-y", bridgePackage}
	if existing != nil {
		if c, ok := existing["command"].(string); ok && c != "" {
			command = c
		}
		if a, ok := existing["args"].([]any); ok && len(a) > 0 {
			args = a
		}
	}
	env := map[string]any{
		"DELEGATE_PRIVATE_KEY":     reuse("DELEGATE_PRIVATE_KEY", delegateKeychainURI),
		"SAFE_ADDRESS":             safe,
		"ALLOWANCE_MODULE_ADDRESS": orDefault(o.AllowanceMod, reuse("ALLOWANCE_MODULE_ADDRESS", defaultAllowanceModule)),
		"USDCE_ADDRESS":            orDefault(o.USDCe, reuse("USDCE_ADDRESS", defaultUSDCe)),
		"RESOURCE_SERVER_URL":      resourceServer,
		"HPP_RPC_URL":              reuse("HPP_RPC_URL", rpc),
		"HPP_NETWORK":              reuse("HPP_NETWORK", network),
		"LOG_LEVEL":                reuse("LOG_LEVEL", "info"),
	}
	// Omit empty optionals — an empty string fails the bridge's url/address
	// validation. RESOURCE_SERVER_URL is optional (local-tools-only when
	// unset); SAFE_ADDRESS is only needed for Safe-funded autoTopup.
	if resourceServer == "" {
		delete(env, "RESOURCE_SERVER_URL")
	}
	if safe == "" {
		delete(env, "SAFE_ADDRESS")
	}
	srv := map[string]any{
		"command": command,
		"args":    args,
		"env":     env,
	}
	servers["hpp-x402"] = srv

	// --- HEARTBEAT.md (optional auto-top-up) ---
	hbPath := filepath.Join(home, ".openclaw", "workspace", "HEARTBEAT.md")
	watermark := orFloat(o.Watermark, 2)
	target := orFloat(o.Target, 5)
	hbContent := heartbeatTask(hub, watermark, target)

	// --- dry-run: preview, write nothing ---
	if o.DryRun {
		fmt.Println("DRY RUN — no files written")
		fmt.Printf("\n• %s\n%s\n", policyPath, indent(toJSON(map[string]any{host: hostEntry})))
		fmt.Printf("\n• %s  (mcp.servers.hpp-x402)\n%s\n", ocPath, indent(toJSON(srv)))
		if o.EnableAuto {
			fmt.Printf("\n• %s\n%s\n", hbPath, indent(hbContent))
		}
		return nil
	}

	if err := writeJSONMap(policyPath, policy, 0o600); err != nil {
		return fmt.Errorf("write policy: %w", err)
	}
	if err := writeJSONMap(ocPath, oc, 0o600); err != nil {
		return fmt.Errorf("write openclaw config: %w", err)
	}
	if o.EnableAuto {
		if err := os.MkdirAll(filepath.Dir(hbPath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(hbPath, []byte(hbContent), 0o644); err != nil {
			return fmt.Errorf("write HEARTBEAT.md: %w", err)
		}
	}

	// Resolve the delegate payment key (best-effort): keep an existing key,
	// or let the user generate/import one. Surface the address — needed to
	// fund/register on a Safe.
	delegateAddr, _ := resolveDelegate(isTTY())

	printSummary(host, safe, resourceServer, delegateAddr, o.EnableAuto)
	return nil
}

func heartbeatTask(hub string, watermark, target float64) string {
	base := strings.TrimRight(hub, "/")
	return fmt.Sprintf(`# HEARTBEAT.md

## HPP credit auto-top-up
- Use the x402_http_call tool. GET %s/api/web3/credit/usage and read "remaining".
- If remaining < %g, POST %s/api/web3/credit/topup with body {"amount": <ceil(%g - remaining)>}.
- If remaining >= %g, do nothing. Top up at most once per run.
`, base, watermark, base, target, watermark)
}

func printSummary(host, safe, resourceServer, delegateAddr string, auto bool) {
	fmt.Println("✓ credit auto-top-up configured")
	fmt.Printf("  • policy: host %s (auth uses your existing hpphub login)\n", host)
	fmt.Println("  • openclaw: bridge registered (mcp.servers.hpp-x402)")
	if delegateAddr != "" {
		fmt.Printf("  • payment wallet (delegate): %s\n", delegateAddr)
	}
	if auto {
		fmt.Println("  • auto-top-up: enabled (HEARTBEAT.md)")
	}
	fmt.Println("\nNext steps:")
	n := 1
	if delegateAddr == "" {
		fmt.Printf("  %d. Create the payment wallet key (prints the delegate ADDRESS):\n", n)
		fmt.Printf("       npx -y -p %s hpp-x402-keychain generate\n", bridgePackage)
		n++
	}
	if safe == "" {
		fmt.Printf("  %d. Fund payments — either:\n", n)
		fmt.Printf("     a) send USDC.e directly to the delegate address above (simplest), or\n")
		fmt.Printf("     b) Safe daily-cap: register the delegate + set an allowance + fund the Safe\n")
		fmt.Printf("        (npx -y -p %s hpp-x402-safe-setup --help), then re-run with --safe <address>.\n", bridgePackage)
		n++
	}
	if resourceServer == "" {
		fmt.Println("  (optional) paid compute/MCP tools need an upstream server — set --resource-server <url>.")
	}
	fmt.Printf("  %d. Restart the gateway:  openclaw gateway restart\n", n)
	fmt.Println("\nVerify anytime:  hpphub topup status")
}

// ---- helpers ----

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
func orFloat(v, def float64) float64 {
	if v == 0 {
		return def
	}
	return v
}
func isLocal(host string) bool {
	return strings.HasPrefix(host, "localhost") || strings.HasPrefix(host, "127.0.0.1")
}

func policyFilePath(home string) string {
	if p := os.Getenv("HPP_X402_CRED_FILE"); p != "" {
		return expandHome(p, home)
	}
	dir := os.Getenv("HPP_X402_HOME")
	if dir == "" {
		dir = filepath.Join(home, ".hpp-x402")
	}
	return filepath.Join(dir, "policy.json")
}
func expandHome(p, home string) string {
	if strings.HasPrefix(p, "~") {
		return filepath.Join(home, strings.TrimLeft(p[1:], `/\`))
	}
	return p
}

func readJSONMap(path string) map[string]any {
	m := map[string]any{}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}
func writeJSONMap(path string, m map[string]any, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), mode)
}
func childMap(m map[string]any, key string) map[string]any {
	if v, ok := m[key].(map[string]any); ok {
		return v
	}
	nm := map[string]any{}
	m[key] = nm
	return nm
}
func toJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}
func indent(s string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = "    " + lines[i]
	}
	return strings.Join(lines, "\n")
}
