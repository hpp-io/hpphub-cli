package topup

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"time"
)

const delegateAccount = "delegate-default"

var addrRe = regexp.MustCompile(`0x[0-9a-fA-F]{40}`)

// runBridgeBin runs one of the bridge's CLI bins via npx and returns combined
// output. Best-effort: callers degrade to guidance if npx/network is absent.
func runBridgeBin(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	full := append([]string{"-y", "-p", bridgePackage}, args...)
	out, err := exec.CommandContext(ctx, "npx", full...).CombinedOutput()
	return string(out), err
}

// ensureDelegateAddress returns the delegate EOA address. When generate is
// true it creates the keychain entry if missing (the key never leaves the OS
// keychain — only the address is returned). When false it only reads.
func ensureDelegateAddress(generate bool) (string, error) {
	if out, err := runBridgeBin("hpp-x402-keychain", "show", delegateAccount); err == nil {
		if a := addrRe.FindString(out); a != "" {
			return a, nil
		}
	}
	if !generate {
		return "", fmt.Errorf("delegate key not set")
	}
	out, err := runBridgeBin("hpp-x402-keychain", "generate", delegateAccount)
	if err != nil {
		return "", fmt.Errorf("keychain generate failed: %w (%s)", err, truncate(out, 200))
	}
	if a := addrRe.FindString(out); a != "" {
		return a, nil
	}
	return "", fmt.Errorf("could not parse delegate address from keychain output")
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
