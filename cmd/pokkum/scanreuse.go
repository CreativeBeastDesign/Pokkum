package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/CreativeBeastDesign/pokkum/internal/core"
	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// registerScanPolicyFlags adds the base-image scan policy flags shared by the
// build command: the fixable-only gate's escape hatch and scan reuse.
func registerScanPolicyFlags(cmd *cobra.Command, flags *buildFlags) {
	cmd.Flags().BoolVar(&flags.failOnUnfixed, "fail-on-unfixed", false,
		"Count base-image vulnerabilities with no available fix toward --fail-on-cve (default: only fixable findings fail it, like trivy's ignore-unfixed mode; unfixed ones are still reported). Env: POKKUM_FAIL_ON_UNFIXED=1; config: security.fail_on_unfixed")
	cmd.Flags().BoolVar(&flags.reuseScan, "reuse-scan", false,
		"Reuse the base-image CVE scan recorded in pokkum.lock when nothing that determines it changed and it is under 24h old, without asking. Never applies to a registry push. Env: POKKUM_REUSE_SCAN=1")
	cmd.Flags().BoolVar(&flags.rescan, "rescan", false,
		"Always scan the base image fresh, even in an interactive terminal where Pokkum would otherwise offer to reuse a recent scan")
}

// resolveFailOnUnfixed: the flag turns it on; otherwise
// POKKUM_FAIL_ON_UNFIXED; otherwise security.fail_on_unfixed.
func resolveFailOnUnfixed(flag bool, projCfg *ports.ProjectConfig) bool {
	if flag {
		return true
	}
	if v, ok := os.LookupEnv("POKKUM_FAIL_ON_UNFIXED"); ok && strings.TrimSpace(v) != "" {
		return envTruthy("POKKUM_FAIL_ON_UNFIXED")
	}
	return projCfg != nil && projCfg.Security.FailOnUnfixed != nil && *projCfg.Security.FailOnUnfixed
}

// scanReuseOptions decides core.BuildOptions.ScanReuse for one build:
//
//   - a registry push never reuses (core enforces this too);
//   - --rescan always scans fresh;
//   - --reuse-scan or POKKUM_REUSE_SCAN=1 reuses a matching record silently;
//   - otherwise, only when stdin AND stderr are terminals (and the output is
//     not JSON), the user is asked; CI, agents and pipes scan fresh.
//
// The prompt itself is returned as the confirm callback: core calls it only
// after it has verified, against the freshly resolved base, that a record
// matching this build exists and is under 24 h old. Core never reads stdin.
func scanReuseOptions(flags *buildFlags, mode core.OutputMode, format ports.OutputFormat, in *os.File, errOut *os.File) (core.ScanReuseMode, func(core.ScanReuseOffer) bool) {
	interactive := in != nil && errOut != nil && term.IsTerminal(int(in.Fd())) && term.IsTerminal(int(errOut.Fd()))
	return decideScanReuse(flags, mode, format, interactive, in, errOut)
}

// decideScanReuse is scanReuseOptions with the terminal check factored out so
// it can be tested without a pty.
func decideScanReuse(flags *buildFlags, mode core.OutputMode, format ports.OutputFormat, interactive bool, in io.Reader, errOut io.Writer) (core.ScanReuseMode, func(core.ScanReuseOffer) bool) {
	switch {
	case mode == core.OutputPush:
		return core.ScanReuseNever, nil
	case flags.rescan:
		return core.ScanReuseNever, nil
	case flags.reuseScan || envTruthy("POKKUM_REUSE_SCAN"):
		return core.ScanReuseAllow, nil
	case interactive && format != ports.FormatJSON:
		return core.ScanReuseAsk, func(offer core.ScanReuseOffer) bool {
			return promptScanReuse(in, errOut, offer)
		}
	default:
		return core.ScanReuseNever, nil
	}
}

// promptScanReuse asks the reuse question on errOut and reads one line from
// in. Empty (Enter) or y/yes means yes; anything else, or a read error, no.
func promptScanReuse(in io.Reader, errOut io.Writer, offer core.ScanReuseOffer) bool {
	_, _ = fmt.Fprintf(errOut, "Base image unchanged since its scan %s ago (%s). Reuse that result? [Y/n] ", humanAge(offer.Age), offer.Summary)
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && line == "" {
		_, _ = fmt.Fprintln(errOut)
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "", "y", "yes":
		return true
	default:
		return false
	}
}

// humanAge renders a scan age to the minute ("<1m", "47m", "3h12m").
func humanAge(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	d = d.Round(time.Minute)
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	if h == 0 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh%02dm", h, m)
}
