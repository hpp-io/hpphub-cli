package topup

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const delegateAccount = "delegate-default"

var (
	addrRe  = regexp.MustCompile(`0x[0-9a-fA-F]{40}`)
	hex64Re = regexp.MustCompile(`^0x[0-9a-fA-F]{64}$`)
)

// runBridgeBin runs a bridge CLI bin via npx (combined output). Best-effort:
// callers degrade to guidance if npx/network is absent.
func runBridgeBin(args ...string) (string, error) {
	return runBridgeBinStdin("", args...)
}

func runBridgeBinStdin(stdin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "npx", append([]string{"-y", "-p", bridgePackage}, args...)...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin + "\n")
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// keychainShow returns the existing delegate address, or "" if none/unavailable.
func keychainShow() string {
	out, err := runBridgeBin("hpp-x402-keychain", "show", delegateAccount)
	if err != nil {
		return ""
	}
	return addrRe.FindString(out)
}

func keychainGenerate() (string, error) {
	out, err := runBridgeBin("hpp-x402-keychain", "generate", delegateAccount)
	if err != nil {
		return "", fmt.Errorf("keychain generate failed: %w (%s)", err, truncate(out, 200))
	}
	if a := addrRe.FindString(out); a != "" {
		return a, nil
	}
	return "", fmt.Errorf("could not parse delegate address")
}

func keychainImport(hexKey string) (string, error) {
	out, err := runBridgeBinStdin(hexKey, "hpp-x402-keychain", "set", delegateAccount, "--stdin")
	if err != nil {
		return "", fmt.Errorf("keychain import failed: %w (%s)", err, truncate(out, 200))
	}
	if a := addrRe.FindString(out); a != "" {
		return a, nil
	}
	return "", fmt.Errorf("could not parse delegate address after import")
}

func isTTY() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// resolveDelegate returns the delegate address, letting the user choose how to
// provide the key:
//   - existing key present  → keep it (Enter), or paste a 0x key to replace
//   - no key present        → generate (Enter), or paste a 0x key to import
//
// Non-interactive (piped/CI): keep existing if present, else generate.
func resolveDelegate(interactive bool) (string, error) {
	existing := keychainShow()

	if !interactive {
		if existing != "" {
			return existing, nil
		}
		return keychainGenerate()
	}

	if existing != "" {
		fmt.Printf("Delegate payment key found: %s\n", existing)
		fmt.Print("  Press Enter to keep it, or paste a different 0x<64hex> key to replace: ")
	} else {
		fmt.Println("No delegate payment key found.")
		fmt.Print("  Press Enter to generate one, or paste an existing 0x<64hex> key to import: ")
	}
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	line = strings.TrimSpace(line)

	switch {
	case line == "" && existing != "":
		return existing, nil
	case line == "":
		return keychainGenerate()
	case hex64Re.MatchString(line):
		return keychainImport(line)
	default:
		return "", fmt.Errorf("expected Enter, or a 0x + 64 hex private key")
	}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
