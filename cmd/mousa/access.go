package main

import (
	"context"
	"crypto/rand"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

func withdrawCommand(ctx context.Context, storePath string, args []string) error {
	flags := newCommandFlags("withdraw")
	sourceID := flags.String("source", "", "external source ID instead of a directory root")
	if err := flags.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	source, label, err := selectSource(*sourceID, flags.Args(), "withdraw")
	if err != nil {
		return err
	}
	store, err := sqlite.OpenExisting(ctx, storePath)
	if err != nil {
		return err
	}
	defer store.Close()
	store = store.WithActivity(directActivity(commandWhy(flags)))
	state, err := store.SourceLifecycle(ctx, source.ID)
	if err != nil {
		return err
	}
	var id mousa.WithdrawalID
	changed := state.CollectionState != mousa.CollectionWithdrawn
	if changed {
		externalID := rand.Text()
		id, err = mousa.NewWithdrawalID(source.ID, externalID)
		if err != nil {
			return err
		}
		withdrawal := mousa.SourceWithdrawal{
			Schema: mousa.SourceWithdrawalSchema, ID: id, SourceID: source.ID,
			ExternalWithdrawalID: externalID, AdapterID: adapterID, AdapterVersion: adapterVersion,
			OccurredAtUsec: time.Now().UnixMicro(),
		}
		if err := store.WithdrawSource(ctx, withdrawal); err != nil {
			return err
		}
	} else {
		id = *state.CurrentWithdrawalID
	}
	return emit(struct {
		Source          string                `json:"source"`
		CollectionState mousa.CollectionState `json:"collection_state"`
		WithdrawalID    mousa.WithdrawalID    `json:"withdrawal_id"`
		Changed         bool                  `json:"changed"`
	}{Source: label, CollectionState: mousa.CollectionWithdrawn, WithdrawalID: id, Changed: changed})
}
