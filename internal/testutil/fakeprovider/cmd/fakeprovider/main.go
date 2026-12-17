// Command fakeprovider is the program internal/testutil/fakeprovider links into a test:
// an enola provider that does what the Spec beside it says.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

type spec struct {
	Version string `json:"version"`
	Marker  string `json:"marker"`
	PerFile string `json:"per_file"`
	Stdout  string `json:"stdout"`
	Stderr  string `json:"stderr"`
	SleepMS int    `json:"sleep_ms"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(strings.TrimSuffix(self, ".exe") + ".json")
	if err != nil {
		return err
	}
	var s spec
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	listing := ""
	for i, a := range args {
		if a == "--version" {
			fmt.Println(s.Version)
			return nil
		}
		if a == "--files" && i+1 < len(args) {
			listing = args[i+1]
		}
	}
	if s.Marker != "" {
		f, err := os.OpenFile(s.Marker, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, werr := f.WriteString("ran\n")
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return werr
		}
	}
	if s.SleepMS > 0 {
		time.Sleep(time.Duration(s.SleepMS) * time.Millisecond)
	}
	out := bufio.NewWriter(os.Stdout)
	if s.PerFile != "" {
		if listing == "" {
			return fmt.Errorf("no listing")
		}
		data, err := os.ReadFile(listing)
		if err != nil {
			return err
		}
		for _, line := range strings.Split(strings.TrimRight(string(data), "\r\n"), "\n") {
			if f := strings.TrimRight(line, "\r"); f != "" {
				_, _ = fmt.Fprintln(out, strings.ReplaceAll(s.PerFile, "{file}", f))
			}
		}
	}
	_, _ = fmt.Fprint(out, s.Stdout) // a write error shows at Flush
	if err := out.Flush(); err != nil {
		return err
	}
	fmt.Fprint(os.Stderr, s.Stderr)
	return nil
}
