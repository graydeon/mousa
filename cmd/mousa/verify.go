package main

import (
	"context"

	"github.com/graydeon/mousa/internal/sqlite"
)

func verifyCommand(ctx context.Context, storePath string, args []string) error {
	flags := newCommandFlags("verify")
	logOnly := flags.Bool("log", false, "check only the append-only log")
	if err := flags.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if storePath == "" {
		return usageError{"verify requires -store"}
	}
	if flags.NArg() != 0 {
		return usageError{"verify accepts only --log"}
	}
	store, err := sqlite.OpenReadOnly(ctx, storePath)
	if err != nil {
		return err
	}
	defer store.Close()
	result := struct {
		Scope string `json:"scope"`
		sqlite.Verification
	}{}
	if *logOnly {
		result.Scope = "log"
		result.RecordCounts, err = store.VerifyLog(ctx)
	} else {
		result.Scope = "store"
		result.Verification, err = store.Verify(ctx)
	}
	if err != nil {
		return err
	}
	return emit(result)
}
