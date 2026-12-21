package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/perf"
)

func TestCLIBurstFlags(t *testing.T) {
	if os.Getenv("PULP_PERF_TEST_CLI_BURST") == "1" {
		if err := run([]string{"-mode", "shared", "-instances", "1", "-calls", "9", "-bursts", "3", "-concurrency", "4", "-burst-pause", "1ms", "-idle-after", "1ms"}, os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	// Each CLI gets its own process and persistent-cache lifecycle.
	command := exec.Command(os.Args[0], "-test.run=^TestCLIBurstFlags$")
	command.Env = append(os.Environ(), "PULP_PERF_TEST_CLI_BURST=1")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		t.Fatal(err, stderr.String())
	}
	var result struct {
		Report perf.Report `json:"report"`
	}
	if err = json.Unmarshal(output, &result); err != nil {
		t.Fatal(err, string(output))
	}
	report := result.Report
	if report.Config.Concurrency != 4 || report.Config.Bursts != 3 || report.Config.Calls != 9 || len(report.Bursts) != 3 || report.Idle == nil || !report.CleanupVerified {
		t.Fatal("CLI burst flags not applied")
	}
	total := 0
	for _, burst := range report.Bursts {
		total += burst.Calls
	}
	if total != 9 {
		t.Fatal("CLI repeated total perburst", total)
	}
}
