// Command eaas-conformance records an EAAS host's answers to a case file and
// compares recordings.
//
//	eaas-conformance record  -host 192.168.1.4 -cases cases.json -out enginedj.json
//	eaas-conformance compare enginedj.json ours.json
//
// compare exits non-zero when the recordings differ.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"enginedj-eaas/conformance"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "record":
		fs := flag.NewFlagSet("record", flag.ExitOnError)
		host := fs.String("host", "", "host IP")
		grpcPort := fs.Int("grpc-port", 50010, "gRPC port")
		httpPort := fs.Int("http-port", 50020, "HTTP port")
		casesFile := fs.String("cases", "", "case file (JSON array)")
		out := fs.String("out", "", "recording to write")
		fs.Parse(os.Args[2:])
		raw, err := os.ReadFile(*casesFile)
		check(err)
		var cases []conformance.Case
		check(json.Unmarshal(raw, &cases))
		results, err := conformance.Record(context.Background(), fmt.Sprintf("%s:%d", *host, *grpcPort), fmt.Sprintf("http://%s:%d", *host, *httpPort), cases)
		check(err)
		data, _ := json.MarshalIndent(results, "", " ")
		check(os.WriteFile(*out, data, 0o644))
		fmt.Printf("recorded %d cases -> %s\n", len(results), *out)
	case "compare":
		if len(os.Args) != 4 {
			usage()
		}
		want, got := load(os.Args[2]), load(os.Args[3])
		diffs := conformance.Compare(want, got)
		for _, d := range diffs {
			fmt.Println(d)
		}
		fmt.Printf("%d cases, %d differences\n", len(want), len(diffs))
		if len(diffs) > 0 {
			os.Exit(1)
		}
	default:
		usage()
	}
}

func load(path string) []conformance.Result {
	raw, err := os.ReadFile(path)
	check(err)
	var r []conformance.Result
	check(json.Unmarshal(raw, &r))
	return r
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: eaas-conformance record -host IP -cases FILE -out FILE | compare A.json B.json")
	os.Exit(2)
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "eaas-conformance:", err)
		os.Exit(1)
	}
}
