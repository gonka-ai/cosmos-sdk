package keeper_test

import (
	"context"
	"errors"
	"time"

	authzkeeper "github.com/cosmos/cosmos-sdk/x/authz/keeper"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
)

func (s *TestSuite) TestGrantHookHandlersReplacementAndDeletion() {
	ctx, grantee, granter := s.ctx, s.addrs[1], s.addrs[0]
	copied := s.authzKeeper
	var saves []authzkeeper.GrantSavedEvent
	var deletes []authzkeeper.GrantDeletedEvent
	s.authzKeeper.SetGrantHookHandlers(authzkeeper.GrantHookHandlers{
		AfterGrantSaved: func(ctx context.Context, e authzkeeper.GrantSavedEvent) error {
			s.Require().Equal(grantee, e.Grantee)
			s.Require().Equal(granter, e.Granter)
			s.Require().Equal(bankSendAuthMsgType, e.MsgTypeURL)
			current, err := e.Current.GetAuthorization()
			s.Require().NoError(err)
			stored, exp := copied.GetAuthorization(ctx, e.Grantee, e.Granter, e.MsgTypeURL)
			s.Require().Equal(current, stored)
			s.Require().Equal(e.Current.Expiration, exp)
			saves = append(saves, e)
			return nil
		},
		AfterGrantDeleted: func(ctx context.Context, e authzkeeper.GrantDeletedEvent) error {
			s.Require().Equal(grantee, e.Grantee)
			s.Require().Equal(granter, e.Granter)
			s.Require().Equal(bankSendAuthMsgType, e.MsgTypeURL)
			stored, _ := copied.GetAuthorization(ctx, e.Grantee, e.Granter, e.MsgTypeURL)
			s.Require().Nil(stored)
			deletes = append(deletes, e)
			return nil
		},
	})

	// A grant with no expiry is still a previous grant on replacement.
	first := &banktypes.SendAuthorization{SpendLimit: coins10}
	s.Require().NoError(copied.SaveGrant(ctx, grantee, granter, first, nil))
	s.Require().Len(saves, 1)
	s.Require().Nil(saves[0].Previous)
	s.Require().Nil(saves[0].Current.Expiration)

	exp := ctx.BlockTime().Add(time.Hour)
	second := &banktypes.SendAuthorization{SpendLimit: coins100}
	s.Require().NoError(copied.SaveGrant(ctx, grantee, granter, second, &exp))
	s.Require().Len(saves, 2)
	s.Require().Empty(deletes)
	s.Require().NotNil(saves[1].Previous)
	previous, err := saves[1].Previous.GetAuthorization()
	s.Require().NoError(err)
	s.Require().Equal(first, previous)
	s.Require().Nil(saves[1].Previous.Expiration)
	s.Require().Equal(&exp, saves[1].Current.Expiration)

	s.Require().NoError(copied.DeleteGrant(ctx, grantee, granter, bankSendAuthMsgType))
	s.Require().Len(deletes, 1)
	removed, err := deletes[0].Previous.GetAuthorization()
	s.Require().NoError(err)
	s.Require().Equal(second, removed)
	s.Require().Equal(&exp, deletes[0].Previous.Expiration)
	s.Require().Error(copied.DeleteGrant(ctx, grantee, granter, bankSendAuthMsgType))
	s.Require().Len(deletes, 1)
}

func (s *TestSuite) TestGrantHookHandlersSaveOnly() {
	ctx, grantee, granter := s.ctx, s.addrs[1], s.addrs[0]
	exp := ctx.BlockTime().Add(time.Minute)
	var saves []authzkeeper.GrantSavedEvent
	s.authzKeeper.SetGrantHookHandlers(authzkeeper.GrantHookHandlers{
		AfterGrantSaved: func(_ context.Context, e authzkeeper.GrantSavedEvent) error {
			saves = append(saves, e)
			return nil
		},
	})
	send := &banktypes.SendAuthorization{SpendLimit: coins10}
	s.Require().NoError(s.authzKeeper.SaveGrant(ctx, grantee, granter, send, &exp))
	later := ctx.WithBlockTime(exp.Add(time.Second))
	s.Require().NoError(s.authzKeeper.SaveGrant(later, grantee, granter, send, nil))
	s.Require().Len(saves, 2)
	s.Require().NotNil(saves[1].Previous)
	s.Require().Equal(&exp, saves[1].Previous.Expiration)
	s.Require().Nil(saves[1].Current.Expiration)
	s.Require().NoError(s.authzKeeper.DeleteGrant(later, grantee, granter, bankSendAuthMsgType))
}

func (s *TestSuite) TestGrantHookHandlersDeleteOnly() {
	ctx, grantee, granter := s.ctx, s.addrs[1], s.addrs[0]
	wantErr := errors.New("delete failed")
	s.authzKeeper.SetGrantHookHandlers(authzkeeper.GrantHookHandlers{
		AfterGrantDeleted: func(context.Context, authzkeeper.GrantDeletedEvent) error { return wantErr },
	})
	send := &banktypes.SendAuthorization{SpendLimit: coins10}
	exp := ctx.BlockTime().Add(time.Minute)
	s.Require().NoError(s.authzKeeper.SaveGrant(ctx, grantee, granter, send, &exp))
	later := ctx.WithBlockTime(exp.Add(time.Second))
	s.Require().NoError(s.authzKeeper.DequeueAndDeleteExpiredGrants(later, 1))
	s.Require().NoError(s.authzKeeper.SaveGrant(later, grantee, granter, send, nil))
	cached, _ := later.CacheContext()
	s.Require().ErrorIs(s.authzKeeper.DeleteGrant(cached, grantee, granter, bankSendAuthMsgType), wantErr)
	stored, _ := s.authzKeeper.GetAuthorization(later, grantee, granter, bankSendAuthMsgType)
	s.Require().Equal(send, stored)
}

func (s *TestSuite) TestGrantHookHandlersSaveError() {
	wantErr := errors.New("save failed")
	s.authzKeeper.SetGrantHookHandlers(authzkeeper.GrantHookHandlers{
		AfterGrantSaved: func(context.Context, authzkeeper.GrantSavedEvent) error { return wantErr },
	})
	cached, _ := s.ctx.CacheContext()
	send := &banktypes.SendAuthorization{SpendLimit: coins10}
	s.Require().ErrorIs(s.authzKeeper.SaveGrant(cached, s.addrs[1], s.addrs[0], send, nil), wantErr)
	stored, _ := s.authzKeeper.GetAuthorization(s.ctx, s.addrs[1], s.addrs[0], bankSendAuthMsgType)
	s.Require().Nil(stored)
}

func (s *TestSuite) TestGrantHookHandlersSingleRegistration() {
	copied := s.authzKeeper
	handlers := authzkeeper.GrantHookHandlers{
		AfterGrantSaved: func(context.Context, authzkeeper.GrantSavedEvent) error { return nil },
	}
	s.Require().Panics(func() { copied.SetGrantHookHandlers(authzkeeper.GrantHookHandlers{}) })
	s.Require().Panics(func() { copied.SetGrantHooks(nil) })
	s.authzKeeper.SetGrantHookHandlers(handlers)
	s.Require().Panics(func() { copied.SetGrantHookHandlers(handlers) })
	s.Require().Panics(func() { copied.SetGrantHooks(&grantHooks{}) })
}

func (s *TestSuite) TestGrantHooksPreventSecondHandlerRegistration() {
	copied := s.authzKeeper
	s.authzKeeper.SetGrantHooks(&grantHooks{})
	s.Require().Panics(func() {
		copied.SetGrantHookHandlers(authzkeeper.GrantHookHandlers{
			AfterGrantDeleted: func(context.Context, authzkeeper.GrantDeletedEvent) error { return nil },
		})
	})
}
