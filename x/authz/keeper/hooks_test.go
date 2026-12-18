package keeper

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

func TestNilGrantHooksSlot(t *testing.T) {
	var k Keeper
	require.NoError(t, k.afterGrantSaved(context.Background(), GrantSavedEvent{}))
	require.NoError(t, k.afterGrantDeleted(context.Background(), GrantDeletedEvent{}))
	require.Panics(t, func() { k.SetGrantHooks(noopHooks{}) })
	require.Panics(t, func() {
		k.SetGrantHookHandlers(GrantHookHandlers{AfterGrantSaved: func(context.Context, GrantSavedEvent) error { return nil }})
	})
}

type noopHooks struct{}

func (noopHooks) AfterGrantSaved(context.Context, sdk.AccAddress, sdk.AccAddress, string, *time.Time) error {
	return nil
}

func (noopHooks) AfterGrantDeleted(context.Context, sdk.AccAddress, sdk.AccAddress, string) error {
	return nil
}
