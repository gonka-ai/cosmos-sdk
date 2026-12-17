package tx_test

import (
	"context"
	"encoding/hex"
	"sync"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/codec"
	"github.com/cosmos/cosmos-sdk/codec/testutil"
	"github.com/cosmos/cosmos-sdk/std"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/x/auth/tx"
)

type ctxKey struct{}

// searchNode serves TxSearch and Tx from a fixed list and records every call.
// It has no Header method, so callers must fall back to Block.
type searchNode struct {
	client.CometRPC
	txs   []*coretypes.ResultTx
	times map[int64]time.Time

	mu         sync.Mutex
	ctxs       []context.Context
	blockCalls []int64
	txProves   []bool
}

func (n *searchNode) record(ctx context.Context) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.ctxs = append(n.ctxs, ctx)
}

func (n *searchNode) TxSearch(ctx context.Context, _ string, _ bool, _, _ *int, _ string) (*coretypes.ResultTxSearch, error) {
	n.record(ctx)
	return &coretypes.ResultTxSearch{Txs: n.txs, TotalCount: len(n.txs)}, nil
}

func (n *searchNode) Tx(ctx context.Context, _ []byte, prove bool) (*coretypes.ResultTx, error) {
	n.record(ctx)
	n.mu.Lock()
	n.txProves = append(n.txProves, prove)
	n.mu.Unlock()
	return n.txs[0], nil
}

func (n *searchNode) Block(ctx context.Context, height *int64) (*coretypes.ResultBlock, error) {
	n.record(ctx)
	n.mu.Lock()
	n.blockCalls = append(n.blockCalls, *height)
	n.mu.Unlock()
	t, ok := n.times[*height]
	if !ok {
		return &coretypes.ResultBlock{}, nil
	}
	return &coretypes.ResultBlock{Block: &cmttypes.Block{Header: cmttypes.Header{Height: *height, Time: t}}}, nil
}

// headerNode adds Header, as the CometBFT local and HTTP clients have.
type headerNode struct {
	*searchNode
	headerCalls []int64
}

func (n *headerNode) Header(ctx context.Context, height *int64) (*coretypes.ResultHeader, error) {
	n.record(ctx)
	n.mu.Lock()
	n.headerCalls = append(n.headerCalls, *height)
	n.mu.Unlock()
	t, ok := n.times[*height]
	if !ok {
		return &coretypes.ResultHeader{}, nil // what CometBFT returns for a missing height
	}
	return &coretypes.ResultHeader{Header: &cmttypes.Header{Height: *height, Time: t}}, nil
}

func newSearchNode(t *testing.T) (*searchNode, client.TxConfig) {
	t.Helper()
	interfaceRegistry := testutil.CodecOptions{}.NewInterfaceRegistry()
	std.RegisterInterfaces(interfaceRegistry)
	txConfig := tx.NewTxConfig(codec.NewProtoCodec(interfaceRegistry), tx.DefaultSignModes)
	txBytes, err := txConfig.TxEncoder()(txConfig.NewTxBuilder().GetTx())
	require.NoError(t, err)

	mk := func(height int64, index uint32) *coretypes.ResultTx {
		return &coretypes.ResultTx{Hash: cmttypes.Tx(txBytes).Hash(), Height: height, Index: index, Tx: txBytes, TxResult: abci.ExecTxResult{}}
	}
	return &searchNode{
		txs: []*coretypes.ResultTx{mk(5, 0), mk(5, 1), mk(7, 0)},
		times: map[int64]time.Time{
			5: time.Date(2026, 11, 23, 11, 0, 0, 0, time.UTC),
			7: time.Date(2026, 11, 23, 11, 0, 6, 0, time.UTC),
		},
	}, txConfig
}

func txServer(node client.CometRPC, txConfig client.TxConfig) txtypes.ServiceServer {
	clientCtx := client.Context{}.WithTxConfig(txConfig).WithClient(node)
	return tx.NewTxServer(clientCtx, nil, nil)
}

func requestCtx() context.Context {
	return context.WithValue(context.Background(), ctxKey{}, "request")
}

func requireRequestCtx(t *testing.T, ctxs []context.Context) {
	t.Helper()
	require.NotEmpty(t, ctxs)
	for _, c := range ctxs {
		require.Equal(t, "request", c.Value(ctxKey{}), "node called without the request context")
	}
}

func TestGetTxsEventReadsHeadersNotBlocks(t *testing.T) {
	base, txConfig := newSearchNode(t)
	node := &headerNode{searchNode: base}

	res, err := txServer(node, txConfig).GetTxsEvent(requestCtx(), &txtypes.GetTxsEventRequest{Query: "tx.height>0", Limit: 100})
	require.NoError(t, err)
	require.Len(t, res.TxResponses, 3)

	require.Empty(t, base.blockCalls, "full blocks loaded")
	require.Equal(t, []int64{5, 7}, node.headerCalls, "one header per distinct height")
	require.Equal(t, "2026-11-23T11:00:00Z", res.TxResponses[0].Timestamp)
	require.Equal(t, "2026-11-23T11:00:00Z", res.TxResponses[1].Timestamp)
	require.Equal(t, "2026-11-23T11:00:06Z", res.TxResponses[2].Timestamp)
	requireRequestCtx(t, base.ctxs)
}

func TestGetTxsEventFallsBackToBlock(t *testing.T) {
	node, txConfig := newSearchNode(t)

	res, err := txServer(node, txConfig).GetTxsEvent(requestCtx(), &txtypes.GetTxsEventRequest{Query: "tx.height>0", Limit: 100})
	require.NoError(t, err)
	require.Len(t, res.TxResponses, 3)
	require.Equal(t, []int64{5, 7}, node.blockCalls)
	require.Equal(t, "2026-11-23T11:00:00Z", res.TxResponses[0].Timestamp)
	require.Equal(t, "2026-11-23T11:00:06Z", res.TxResponses[2].Timestamp)
	requireRequestCtx(t, node.ctxs)
}

func TestGetTxsEventStopsOnCancelledContext(t *testing.T) {
	base, txConfig := newSearchNode(t)
	node := &headerNode{searchNode: base}

	ctx, cancel := context.WithCancel(requestCtx())
	cancel()
	_, err := txServer(node, txConfig).GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: "tx.height>0", Limit: 100})
	require.ErrorContains(t, err, context.Canceled.Error())
	require.Empty(t, node.headerCalls)
	require.Empty(t, base.blockCalls)
	// The search itself got the cancelled context, so a node that honours it stops too.
	require.Len(t, base.ctxs, 1)
	require.ErrorIs(t, base.ctxs[0].Err(), context.Canceled)
}

func TestGetTxsEventMissingHeaderIsAnError(t *testing.T) {
	base, txConfig := newSearchNode(t)
	delete(base.times, 7) // pruned height
	node := &headerNode{searchNode: base}

	_, err := txServer(node, txConfig).GetTxsEvent(requestCtx(), &txtypes.GetTxsEventRequest{Query: "tx.height>0", Limit: 100})
	require.ErrorContains(t, err, "height 7 is not available")

	// Same without Header: used to dereference a nil block.
	_, err = txServer(base, txConfig).GetTxsEvent(requestCtx(), &txtypes.GetTxsEventRequest{Query: "tx.height>0", Limit: 100})
	require.ErrorContains(t, err, "height 7 is not available")
}

// A tx whose block header is gone (pruned) is an error, not "tx not found":
// the tx is in the index.
func TestGetTxMissingHeaderIsNotNotFound(t *testing.T) {
	base, txConfig := newSearchNode(t)
	delete(base.times, 5)
	node := &headerNode{searchNode: base}

	_, err := txServer(node, txConfig).GetTx(requestCtx(), &txtypes.GetTxRequest{Hash: hex.EncodeToString(base.txs[0].Hash)})
	require.ErrorContains(t, err, "height 5 is not available")
	require.NotEqual(t, codes.NotFound, status.Code(err))
}

func TestGetTxReadsHeaderWithRequestContext(t *testing.T) {
	base, txConfig := newSearchNode(t)
	node := &headerNode{searchNode: base}

	res, err := txServer(node, txConfig).GetTx(requestCtx(), &txtypes.GetTxRequest{Hash: hex.EncodeToString(base.txs[0].Hash)})
	require.NoError(t, err)
	require.Equal(t, "2026-11-23T11:00:00Z", res.TxResponse.Timestamp)
	require.Empty(t, base.blockCalls)
	require.Equal(t, []int64{5}, node.headerCalls)
	require.Equal(t, []bool{false}, base.txProves, "prove=true loads the whole block for a proof GetTx never returns")
	requireRequestCtx(t, base.ctxs)
}

func TestQueryTxsByEventsKeepsOldSignature(t *testing.T) {
	base, txConfig := newSearchNode(t)
	node := &headerNode{searchNode: base}
	clientCtx := client.Context{}.WithTxConfig(txConfig).WithClient(node)

	res, err := tx.QueryTxsByEvents(clientCtx, 1, 100, "tx.height>0", "")
	require.NoError(t, err)
	require.Len(t, res.Txs, 3)
	require.Empty(t, base.blockCalls)

	out, err := tx.QueryTx(clientCtx, hex.EncodeToString(base.txs[0].Hash))
	require.NoError(t, err)
	require.Equal(t, "2026-11-23T11:00:00Z", out.Timestamp)
}
