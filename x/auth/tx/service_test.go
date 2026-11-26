package tx_test

import (
	"context"
	"runtime"
	"testing"
	"time"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/stretchr/testify/require"

	"cosmossdk.io/log/v2"

	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/codec"
	"github.com/cosmos/cosmos-sdk/codec/testutil"
	"github.com/cosmos/cosmos-sdk/std"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/query"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/x/auth/tx"
)

type blockClient struct {
	client.CometRPC
	block *cmttypes.Block
}

func (c blockClient) Block(_ context.Context, _ *int64) (*coretypes.ResultBlock, error) {
	return &coretypes.ResultBlock{Block: c.block}, nil
}

// Test flow:
//  1. Build a tx server backed by a fake node that serves a block with 150 txs.
//  2. Call GetBlockWithTxs with a pagination limit of 1<<40.
//  3. Check the call returns within a second without error, allocates in
//     proportion to the block (not the limit) and returns all 150 txs, as a
//     limit above the block's size always did.
func TestGetBlockWithTxsHugeLimit(t *testing.T) {
	interfaceRegistry := testutil.CodecOptions{}.NewInterfaceRegistry()
	std.RegisterInterfaces(interfaceRegistry)
	txConfig := tx.NewTxConfig(codec.NewProtoCodec(interfaceRegistry), tx.DefaultSignModes)

	txBytes, err := txConfig.TxEncoder()(txConfig.NewTxBuilder().GetTx())
	require.NoError(t, err)
	txs := make(cmttypes.Txs, 150)
	for i := range txs {
		txs[i] = txBytes
	}
	block := &cmttypes.Block{Data: cmttypes.Data{Txs: txs}}

	clientCtx := client.Context{}.WithTxConfig(txConfig).WithClient(blockClient{block: block})
	srv := tx.NewTxServer(clientCtx, nil, interfaceRegistry)
	ctx := sdk.NewContext(nil, cmtproto.Header{Height: 1}, false, log.NewNopLogger())

	done := make(chan struct{})
	var res *txtypes.GetBlockWithTxsResponse
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	go func() {
		defer close(done)
		res, err = srv.GetBlockWithTxs(ctx, &txtypes.GetBlockWithTxsRequest{
			Height:     1,
			Pagination: &query.PageRequest{Limit: 1 << 40},
		})
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for GetBlockWithTxs to return")
	}
	runtime.ReadMemStats(&after)
	require.NoError(t, err)
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(64<<20), "allocation grows with the limit")
	require.Len(t, res.Txs, 150)
	require.Equal(t, uint64(150), res.Pagination.Total)

	// A small limit still pages as before.
	res, err = srv.GetBlockWithTxs(ctx, &txtypes.GetBlockWithTxsRequest{
		Height: 1, Pagination: &query.PageRequest{Offset: 140, Limit: 20},
	})
	require.NoError(t, err)
	require.Len(t, res.Txs, 10)
}
