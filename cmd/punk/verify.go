package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/hypervisor-io/punk-records/internal/memory"
	"github.com/hypervisor-io/punk-records/internal/store"
)

func importMemoryJSONL(ctx context.Context, mem *memory.Store, ns string, in io.Reader, out, warnings io.Writer) error {
	report, err := mem.ImportJSONLWithReport(ctx, ns, in)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "imported %d, skipped %d, blocked %d\n", report.Imported, report.Skipped, report.Blocked)
	if report.Legacy > 0 {
		fmt.Fprintf(warnings, "warning: %d legacy revisions use inferred validity windows. Missing expiry, provenance, ranking data, embeddings and links cannot be recovered.\n", report.Legacy)
	}
	if report.Redacted > 0 || report.Blocked > 0 {
		fmt.Fprintf(warnings, "warning: destination policy redacted %d records and blocked %d. Review the changes before cutover.\n", report.Redacted, report.Blocked)
	}
	return nil
}

func cmdVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	cfgPath := fs.String("config", "config.yaml", "path to namespace database config")
	ns := fs.String("ns", "", "compare namespace with the original JSONL export on stdin")
	snapshot := fs.String("backup", "", "check a standalone SQLite snapshot")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if (*ns == "") == (*snapshot == "") || fs.NArg() != 0 {
		return errors.New("usage: punk verify --ns NAME [--config FILE] < export.jsonl | punk verify --backup FILE")
	}
	ctx := context.Background()
	if *snapshot != "" {
		if err := store.VerifySQLiteBackup(ctx, *snapshot); err != nil {
			return err
		}
		fmt.Printf("verified SQLite snapshot %s (integrity, core schema, foreign keys)\n", *snapshot)
		return nil
	}
	mem, closeDB, err := openMemory(*cfgPath)
	if err != nil {
		return err
	}
	defer closeDB()
	if err := mem.VerifyJSONL(ctx, *ns, os.Stdin); err != nil {
		return err
	}
	fmt.Printf("verified namespace %q against export (revisions, metadata and links)\n", *ns)
	return nil
}
