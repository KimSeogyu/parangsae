package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	f1 "f1_pension_rebal_forward"
)

func main() {
	forwardLive := flag.Bool("forward-live", false, "run live forward paper snapshot")
	outDir := flag.String("out-dir", "/home/agent/.gemini/antigravity/scratch/parangsae/data/f1_pension_rebal_forward", "output directory")
	moduleDir := flag.String("module-dir", "/home/agent/.gemini/antigravity/brain/27e931e8-ddbf-48dc-9a68-c576b41b8fd0/scratch/f1_pension_rebal_forward", "module directory")
	asOf := flag.String("as-of", time.Now().UTC().Format("2006-01-02"), "as-of UTC date YYYY-MM-DD")
	flag.Parse()

	if !*forwardLive {
		fmt.Fprintln(os.Stderr, "flag -forward-live is required")
		os.Exit(2)
	}

	row, appended, err := f1.RunForwardLive(*outDir, *moduleDir, *asOf)
	if err != nil {
		fmt.Fprintf(os.Stderr, "f1_pension_rebal failed: %v\n", err)
		os.Exit(1)
	}
	out := struct {
		Appended bool                `json:"appended"`
		Row      f1.ForwardLedgerRow `json:"row"`
	}{
		Appended: appended,
		Row:      row,
	}
	enc, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "marshal output: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(string(enc))
}
