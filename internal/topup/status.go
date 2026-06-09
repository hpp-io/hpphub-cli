package topup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/hpp-io/hpphub-cli/internal/config"
)

// Status checks whether credit auto-top-up is actually wired and working:
// login, delegate key, Hub reachability, delegate balance, gateway. Read-only.
// hubOverride targets a specific Hub (defaults to the logged-in hub_url).
func Status(hubOverride string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	fmt.Println("x402 credit top-up — status")
	fmt.Println()

	if !cfg.IsLoggedIn() {
		fmt.Println("  ✗ not logged in — run 'hpphub login'")
		return nil
	}
	fmt.Printf("  ✓ logged in (%s)\n", cfg.Email)

	home, _ := os.UserHomeDir()
	env := bridgeEnv(readJSONMap(filepath.Join(home, ".openclaw", "openclaw.json")))
	rpc := envOr(env, "HPP_RPC_URL", defaultRPC)
	usdce := envOr(env, "USDCE_ADDRESS", defaultUSDCe)
	hub := cfg.GetHubURL()
	if hubOverride != "" {
		hub = hubOverride
	}

	// bridge registered?
	if len(env) == 0 {
		fmt.Println("  ✗ bridge not registered in OpenClaw — run 'hpphub topup setup'")
	} else {
		fmt.Println("  ✓ bridge registered (mcp.servers.hpp-x402)")
	}

	// delegate key
	addr, kerr := ensureDelegateAddress(false)
	if kerr != nil {
		fmt.Println("  ✗ delegate key: not set — run: npx -y -p " + bridgePackage + " hpp-x402-keychain generate")
	} else {
		fmt.Printf("  ✓ delegate key: %s\n", addr)
	}

	// Hub reachable + credit
	if rem, err := hubUsage(hub, cfg.APIKey); err != nil {
		fmt.Printf("  ✗ Hub credit endpoint: %v\n", err)
	} else {
		fmt.Printf("  ✓ Hub reachable — remaining credit: %.4f\n", rem)
	}

	// delegate on-chain USDC.e balance
	if addr != "" {
		if bal, err := erc20Balance(rpc, usdce, addr); err != nil {
			fmt.Printf("  ⚠ delegate USDC.e balance: %v\n", err)
		} else {
			fmt.Printf("  ✓ delegate USDC.e balance: %.4f\n", bal)
		}
	}

	// Safe (funding source for autoTopup)
	if safe := env["SAFE_ADDRESS"]; safe != "" {
		fmt.Printf("  • Safe (autoTopup source): %s\n", safe)
	} else {
		fmt.Println("  • Safe: not set — delegate is funded directly (no daily-cap autoTopup)")
	}

	// gateway
	if err := exec.Command("openclaw", "health").Run(); err != nil {
		fmt.Println("  ⚠ openclaw gateway: not reachable — run 'openclaw gateway restart'")
	} else {
		fmt.Println("  ✓ openclaw gateway: running")
	}
	return nil
}

func bridgeEnv(oc map[string]any) map[string]string {
	out := map[string]string{}
	mcp, _ := oc["mcp"].(map[string]any)
	servers, _ := mcp["servers"].(map[string]any)
	srv, _ := servers["hpp-x402"].(map[string]any)
	env, _ := srv["env"].(map[string]any)
	for k, v := range env {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

func envOr(env map[string]string, k, def string) string {
	if v := env[k]; v != "" {
		return v
	}
	return def
}

func hubUsage(hub, apiKey string) (float64, error) {
	req, _ := http.NewRequest("GET", strings.TrimRight(hub, "/")+"/api/web3/credit/usage", nil)
	req.Header.Set("X-Api-Key", apiKey)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var d struct {
		Remaining float64 `json:"remaining"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return 0, fmt.Errorf("unexpected response (not the credit endpoint?)")
	}
	return d.Remaining, nil
}

func erc20Balance(rpc, token, addr string) (float64, error) {
	data := "0x70a08231" + "000000000000000000000000" + strings.ToLower(strings.TrimPrefix(addr, "0x"))
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "eth_call",
		"params": []any{map[string]string{"to": token, "data": data}, "latest"},
	})
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Post(rpc, "application/json", bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	var r struct {
		Result string `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return 0, err
	}
	if r.Error != nil {
		return 0, fmt.Errorf("%s", r.Error.Message)
	}
	if r.Result == "" || r.Result == "0x" {
		return 0, nil
	}
	n, ok := new(big.Int).SetString(strings.TrimPrefix(r.Result, "0x"), 16)
	if !ok {
		return 0, fmt.Errorf("bad eth_call result")
	}
	f, _ := new(big.Float).Quo(new(big.Float).SetInt(n), big.NewFloat(1e6)).Float64()
	return f, nil
}
