package keeper

import (
	"context"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
)

// GrantSavedEvent describes a successful SaveGrant. Previous is nil if there
// was no stored grant for this grantee, granter and message type. It may
// contain an expired grant that has not yet been pruned.
type GrantSavedEvent struct {
	Grantee    sdk.AccAddress
	Granter    sdk.AccAddress
	MsgTypeURL string
	Previous   *authz.Grant
	Current    authz.Grant
}

// GrantDeletedEvent includes the grant removed by DeleteGrant.
type GrantDeletedEvent struct {
	Grantee    sdk.AccAddress
	Granter    sdk.AccAddress
	MsgTypeURL string
	Previous   authz.Grant
}

// GrantHookHandlers receives synchronous notifications after the store write and
// the corresponding SDK event. Use keyed fields and omit unwanted handlers.
// Treat event data as read-only. Handler errors propagate to the caller,
// which must discard the failed context as for any failed message.
//
// Expiry pruning and internal authorization updates during execution do not
// invoke handlers. A replacement invokes only AfterGrantSaved.
type GrantHookHandlers struct {
	AfterGrantSaved   func(context.Context, GrantSavedEvent) error
	AfterGrantDeleted func(context.Context, GrantDeletedEvent) error
}

func (h GrantHookHandlers) empty() bool {
	return h.AfterGrantSaved == nil && h.AfterGrantDeleted == nil
}

// GrantHooks observes saves and deletions without the previous grant.
//
// Deprecated: use GrantHookHandlers with SetGrantHookHandlers.
type GrantHooks interface {
	AfterGrantSaved(ctx context.Context, grantee, granter sdk.AccAddress, msgTypeURL string, expiration *time.Time) error
	AfterGrantDeleted(ctx context.Context, grantee, granter sdk.AccAddress, msgTypeURL string) error
}

// grantHooksSlot is shared by every copy of a keeper. ProvideModule registers
// one copy as the message server while the app holds another.
type grantHooksSlot struct{ handlers GrantHookHandlers }

// SetGrantHookHandlers installs handlers on all copies of this keeper. Call it
// once during initialization. An empty registration, a second registration
// through either API or a keeper built without NewKeeper causes a panic.
func (k Keeper) SetGrantHookHandlers(handlers GrantHookHandlers) {
	if k.grantHooks == nil {
		panic("authz: keeper was not constructed with NewKeeper")
	}
	if handlers.empty() {
		panic("authz: empty grant hook handlers")
	}
	if !k.grantHooks.handlers.empty() {
		panic("authz: grant hooks already set")
	}
	k.grantHooks.handlers = handlers
}

// SetGrantHooks installs the legacy hooks on every copy of this keeper.
//
// Deprecated: use SetGrantHookHandlers.
func (k Keeper) SetGrantHooks(h GrantHooks) {
	if h == nil {
		panic("authz: nil grant hooks")
	}
	k.SetGrantHookHandlers(GrantHookHandlers{
		AfterGrantSaved: func(ctx context.Context, e GrantSavedEvent) error {
			return h.AfterGrantSaved(ctx, e.Grantee, e.Granter, e.MsgTypeURL, e.Current.Expiration)
		},
		AfterGrantDeleted: func(ctx context.Context, e GrantDeletedEvent) error {
			return h.AfterGrantDeleted(ctx, e.Grantee, e.Granter, e.MsgTypeURL)
		},
	})
}

func (k Keeper) afterGrantSaved(ctx context.Context, event GrantSavedEvent) error {
	if k.grantHooks == nil || k.grantHooks.handlers.AfterGrantSaved == nil {
		return nil
	}
	return k.grantHooks.handlers.AfterGrantSaved(ctx, event)
}

func (k Keeper) afterGrantDeleted(ctx context.Context, event GrantDeletedEvent) error {
	if k.grantHooks == nil || k.grantHooks.handlers.AfterGrantDeleted == nil {
		return nil
	}
	return k.grantHooks.handlers.AfterGrantDeleted(ctx, event)
}
