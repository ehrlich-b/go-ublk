// Command ublk-feature-explain explains negotiation using a supplied JSON report.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"

	ublk "ublk.ehrlich.dev/go-ublk"
)

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("ublk-feature-explain", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	requested := fs.String("requested", "", "requested flags (decimal or 0x hexadecimal)")
	fixture := fs.String("supported", "", "JSON report path")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		fs.SetOutput(os.Stderr)
		fs.PrintDefaults()
		return nil
	} else if err != nil {
		return err
	}
	if *requested == "" || *fixture == "" || fs.NArg() != 0 {
		return errors.New("usage: ublk-feature-explain -requested FLAGS -supported REPORT.json")
	}
	flags, err := strconv.ParseUint(*requested, 0, 64)
	if err != nil {
		return fmt.Errorf("requested: %w", err)
	}
	f, err := os.Open(*fixture)
	if err != nil {
		return err
	}
	defer f.Close()
	var report struct {
		Flags *uint64 `json:"flags"`
		Known *bool   `json:"known"`
	}
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&report); err != nil {
		return fmt.Errorf("report: %w", err)
	}
	if report.Flags == nil || report.Known == nil {
		return errors.New("report requires flags and known")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("report must contain exactly one JSON object")
	}
	return json.NewEncoder(out).Encode(ublk.ExplainFeatures(flags, *report.Flags, *report.Known))
}
func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}
