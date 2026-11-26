package tx_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/libs/bytes"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	rpcclient "github.com/cometbft/cometbft/rpc/client"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"cosmossdk.io/log/v2"

	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/codec"
	"github.com/cosmos/cosmos-sdk/codec/testutil"
	"github.com/cosmos/cosmos-sdk/server/api"
	"github.com/cosmos/cosmos-sdk/std"
	"github.com/cosmos/cosmos-sdk/testutil/testdata"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/query"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/x/auth/tx"
)

// gatewayNode is searchNode plus what the REST gateway needs without gRPC:
// ABCIInfo for the latest height, Block for GetBlockWithTxs, and ABCIQuery,
// which records every path the gateway sends over ABCI.
type gatewayNode struct {
	*headerNode
	last  int64
	block *cmttypes.Block
	// blockPanic, when set, makes Block panic with this value.
	blockPanic string

	qmu     sync.Mutex
	queries []string
}

func (n *gatewayNode) ABCIInfo(context.Context) (*coretypes.ResultABCIInfo, error) {
	return &coretypes.ResultABCIInfo{Response: abci.ResponseInfo{Data: "app", LastBlockHeight: n.last}}, nil
}

func (n *gatewayNode) Block(ctx context.Context, height *int64) (*coretypes.ResultBlock, error) {
	n.record(ctx)
	if n.blockPanic != "" {
		panic(n.blockPanic)
	}
	return &coretypes.ResultBlock{Block: n.block}, nil
}

func (n *gatewayNode) ABCIQueryWithOptions(_ context.Context, path string, _ bytes.HexBytes, _ rpcclient.ABCIQueryOptions) (*coretypes.ResultABCIQuery, error) {
	n.qmu.Lock()
	n.queries = append(n.queries, path)
	n.qmu.Unlock()
	return &coretypes.ResultABCIQuery{Response: abci.ResponseQuery{Code: 0, Height: n.last}}, nil
}

func newGateway(t *testing.T, grpcClient *grpc.ClientConn) (*gatewayNode, http.Handler) {
	t.Helper()
	base, txConfig := newSearchNode(t)
	block := &cmttypes.Block{Data: cmttypes.Data{Txs: cmttypes.Txs{base.txs[0].Tx, base.txs[1].Tx}}}
	node := &gatewayNode{headerNode: &headerNode{searchNode: base}, last: 9, block: block}
	clientCtx := client.Context{}.WithTxConfig(txConfig).WithClient(node).WithGRPCClient(grpcClient)
	srv := api.New(clientCtx, log.NewNopLogger(), nil)
	tx.RegisterGRPCGatewayRoutes(clientCtx, srv.GRPCGatewayRouter)
	return node, srv.GRPCGatewayRouter
}

func get(t *testing.T, h http.Handler, url string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, url, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Test flow:
//  1. Mount the tx service gateway on a client context without a gRPC client,
//     as the API server does when [grpc] is disabled.
//  2. Call GetTxsEvent and GetBlockWithTxs over REST.
//  3. Check they answer from the node (not over ABCI, which BaseApp refuses),
//     with the latest height in x-cosmos-block-height, while GetTx still goes
//     over ABCI as before.
func TestGatewayWithoutGRPCServesSearchInProcess(t *testing.T) {
	node, h := newGateway(t, nil)

	rec := get(t, h, "/cosmos/tx/v1beta1/txs?query=tx.height%3E0&limit=100")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var events struct {
		TxResponses []json.RawMessage `json:"tx_responses"`
		Total       string            `json:"total"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &events))
	require.Len(t, events.TxResponses, 3)
	require.Equal(t, "3", events.Total)
	require.Equal(t, "9", rec.Header().Get("x-cosmos-block-height"))

	rec = get(t, h, "/cosmos/tx/v1beta1/txs/block/5")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var blk struct {
		Txs        []json.RawMessage `json:"txs"`
		Pagination struct {
			Total string `json:"total"`
		} `json:"pagination"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &blk))
	require.Len(t, blk.Txs, 2)
	require.Equal(t, "2", blk.Pagination.Total)
	require.Equal(t, "9", rec.Header().Get("x-cosmos-block-height"))

	require.Empty(t, node.queries, "search methods must not go over ABCI")

	get(t, h, "/cosmos/tx/v1beta1/txs/"+"AB")
	require.Equal(t, []string{"/cosmos.tx.v1beta1.Service/GetTx"}, node.queries)
}

// Test flow:
//  1. Same gateway without gRPC.
//  2. Send requests the ABCI route rejected: height 0, a height above the
//     latest, a height header in the future, and a node error during search.
//  3. Check each gets the HTTP status the ABCI route mapped it to.
func TestGatewayWithoutGRPCKeepsABCIErrorCodes(t *testing.T) {
	_, h := newGateway(t, nil)

	for _, tc := range []struct {
		name, url, height string
		code              int
		msg               string
	}{
		// SDK errors carry gRPC status Unknown -> ErrUnknownRequest -> Unknown
		{"height 0", "/cosmos/tx/v1beta1/txs/block/0", "", http.StatusInternalServerError, "height must not be less than 1"},
		{"above latest", "/cosmos/tx/v1beta1/txs/block/10", "", http.StatusInternalServerError, "greater than the current height 9: invalid height: unknown request"},
		// BaseApp's own height check -> ErrInvalidHeight -> Unknown
		{"future header", "/cosmos/tx/v1beta1/txs/block/5", "10", http.StatusInternalServerError, "cannot query with height in the future"},
		// header below latest caps the current height, as the query context did
		{"old header", "/cosmos/tx/v1beta1/txs/block/7", "6", http.StatusInternalServerError, "greater than the current height 6"},
		// status Internal -> ErrUnknownRequest -> Unknown
		{"empty query", "/cosmos/tx/v1beta1/txs?query=", "", http.StatusInternalServerError, "desc = query cannot be empty: unknown request"},
		// rejected by client.Context.Invoke itself, before any query
		{"bad header", "/cosmos/tx/v1beta1/txs/block/5", "-1", http.StatusInternalServerError, "must be >= 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hdr []string
			if tc.height != "" {
				hdr = []string{"x-cosmos-block-height", tc.height}
			}
			rec := get(t, h, tc.url, hdr...)
			require.Equal(t, tc.code, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), tc.msg)
		})
	}
}

// Test flow:
// 1. Mount the gateway on a client context that has a gRPC client.
// 2. Check the search methods are forwarded to it and the node is not called.
func TestGatewayWithGRPCForwardsSearch(t *testing.T) {
	conn, err := grpc.NewClient("passthrough:///unused", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()
	node, h := newGateway(t, conn)

	rec := get(t, h, "/cosmos/tx/v1beta1/txs?query=tx.height%3E0")
	require.NotEqual(t, http.StatusOK, rec.Code) // nothing listens behind the gRPC client
	require.Empty(t, node.ctxs, "node must not be called when gRPC is enabled")
	require.Empty(t, node.queries)
}

// Test flow:
//  1. Use the tx service Go client on a client.Context without gRPC, as CLI and
//     tooling pointed at a CometBFT RPC endpoint do.
//  2. Call GetTxsEvent and GetBlockWithTxs, asking for the response header.
//  3. Check both are answered through the CometBFT client, never as ABCI
//     queries, with the height header set.
func TestServiceClientWithoutGRPCServesSearchClientSide(t *testing.T) {
	base, txConfig := newSearchNode(t)
	block := &cmttypes.Block{Data: cmttypes.Data{Txs: cmttypes.Txs{base.txs[0].Tx}}}
	node := &gatewayNode{headerNode: &headerNode{searchNode: base}, last: 9, block: block}
	qc := txtypes.NewServiceClient(client.Context{}.WithTxConfig(txConfig).WithClient(node))

	var md metadata.MD
	res, err := qc.GetTxsEvent(requestCtx(), &txtypes.GetTxsEventRequest{Query: "tx.height>0", Limit: 100}, grpc.Header(&md))
	require.NoError(t, err)
	require.Len(t, res.TxResponses, 3)
	require.Equal(t, []string{"9"}, md.Get("x-cosmos-block-height"))
	requireRequestCtx(t, base.ctxs)

	md = nil
	blk, err := qc.GetBlockWithTxs(metadata.AppendToOutgoingContext(requestCtx(), "x-cosmos-block-height", "8"),
		&txtypes.GetBlockWithTxsRequest{Height: 8}, grpc.Header(&md))
	require.NoError(t, err)
	require.Len(t, blk.Txs, 1)
	require.Equal(t, []string{"8"}, md.Get("x-cosmos-block-height"))

	_, err = qc.GetBlockWithTxs(requestCtx(), &txtypes.GetBlockWithTxsRequest{Height: 10})
	require.Equal(t, codes.Unknown, status.Code(err))
	require.ErrorContains(t, err, "greater than the current height 9")

	require.Empty(t, node.queries)
}

// Review finding: a panic in a client-side query crashed the calling process.
// On the ABCI route BaseApp recovered it as ErrPanic and the client got
// codes.Unknown; it gets the same now.
//
// On v0.53 the panic came from the reverse page of an empty block, which
// indexed past the end. v0.55 caps the limit at the block's tx count, so that
// request now returns an empty page. The panic here comes from the node.
func TestServiceClientWithoutGRPCRecoversPanic(t *testing.T) {
	base, txConfig := newSearchNode(t)
	node := &gatewayNode{headerNode: &headerNode{searchNode: base}, last: 9, block: &cmttypes.Block{}}
	qc := txtypes.NewServiceClient(client.Context{}.WithTxConfig(txConfig).WithClient(node))
	reversePage := &txtypes.GetBlockWithTxsRequest{
		Height: 8, Pagination: &query.PageRequest{Offset: 1, Limit: 10, Reverse: true},
	}

	res, err := qc.GetBlockWithTxs(requestCtx(), reversePage)
	require.NoError(t, err)
	require.Empty(t, res.Txs)

	node.blockPanic = "block failed"
	require.NotPanics(t, func() {
		_, err = qc.GetBlockWithTxs(requestCtx(), reversePage)
	})
	require.Equal(t, codes.Unknown, status.Code(err))
	require.Equal(t, "block failed: panic", status.Convert(err).Message())

	// The gateway of a node without gRPC answers like the ABCI route did.
	gw, h := newGateway(t, nil)
	gw.blockPanic = "block failed"
	rec := get(t, h, "/cosmos/tx/v1beta1/txs/block/8?pagination.offset=1&pagination.limit=10&pagination.reverse=true")
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	var body struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, int(codes.Unknown), body.Code)
	require.Contains(t, body.Message, "block failed")
}

// Review finding: without a TxConfig the client-side queries dereferenced a
// nil decoder.
func TestServiceClientWithoutGRPCNeedsTxConfig(t *testing.T) {
	base, _ := newSearchNode(t)
	block := &cmttypes.Block{Data: cmttypes.Data{Txs: cmttypes.Txs{base.txs[0].Tx}}}
	node := &gatewayNode{headerNode: &headerNode{searchNode: base}, last: 9, block: block}
	qc := txtypes.NewServiceClient(client.Context{}.WithClient(node))

	var errs [2]error
	require.NotPanics(t, func() {
		_, errs[0] = qc.GetTxsEvent(requestCtx(), &txtypes.GetTxsEventRequest{Query: "tx.height>0", Limit: 100})
		_, errs[1] = qc.GetBlockWithTxs(requestCtx(), &txtypes.GetBlockWithTxsRequest{Height: 8})
	})
	for _, err := range errs {
		require.Equal(t, codes.FailedPrecondition, status.Code(err))
		require.ErrorContains(t, err, "client.Context.TxConfig")
	}
	require.Empty(t, node.queries)
}

// Review finding: a tx whose message type the client's registry lacks was
// dropped from GetBlockWithTxs (txs=0, total=1) instead of failing, as
// unpacking the ABCI response did before.
func TestServiceClientWithoutGRPCReportsUndecodableTx(t *testing.T) {
	full := testutil.CodecOptions{}.NewInterfaceRegistry()
	std.RegisterInterfaces(full)
	testdata.RegisterInterfaces(full)
	fullConfig := tx.NewTxConfig(codec.NewProtoCodec(full), tx.DefaultSignModes)
	b := fullConfig.NewTxBuilder()
	require.NoError(t, b.SetMsgs(&testdata.TestMsg{Signers: []string{"cosmos1qypqxpq9qcrsszg2pvxq6rs0zqg3yyc5lzv7xu"}}))
	txBytes, err := fullConfig.TxEncoder()(b.GetTx())
	require.NoError(t, err)

	base, txConfig := newSearchNode(t) // registry without testdata types
	node := &gatewayNode{headerNode: &headerNode{searchNode: base}, last: 9,
		block: &cmttypes.Block{Data: cmttypes.Data{Txs: cmttypes.Txs{txBytes}}}}
	qc := txtypes.NewServiceClient(client.Context{}.WithTxConfig(txConfig).WithClient(node))
	res, err := qc.GetBlockWithTxs(requestCtx(), &txtypes.GetBlockWithTxsRequest{Height: 8})
	require.Error(t, err, "got %v", res)
	require.ErrorContains(t, err, "decoding a tx of block 8")
	require.ErrorContains(t, err, "unable to resolve type URL /testpb.TestMsg")
	require.NotContains(t, err.Error(), ".go:", "error leaks a source path")

	// With the type registered it decodes.
	qc = txtypes.NewServiceClient(client.Context{}.WithTxConfig(fullConfig).WithClient(node))
	res, err = qc.GetBlockWithTxs(requestCtx(), &txtypes.GetBlockWithTxsRequest{Height: 8})
	require.NoError(t, err)
	require.Len(t, res.Txs, 1)
}

type panickingSearchNode struct{ *gatewayNode }

func (panickingSearchNode) TxSearch(context.Context, string, bool, *int, *int, string) (*coretypes.ResultTxSearch, error) {
	panic("search failed")
}

func TestServiceClientWithoutGRPCRecoversSearchPanic(t *testing.T) {
	base, txConfig := newSearchNode(t)
	node := panickingSearchNode{&gatewayNode{headerNode: &headerNode{searchNode: base}, last: 9}}
	qc := txtypes.NewServiceClient(client.Context{}.WithTxConfig(txConfig).WithClient(node))
	var err error
	require.NotPanics(t, func() {
		_, err = qc.GetTxsEvent(requestCtx(), &txtypes.GetTxsEventRequest{Query: "tx.height>0", Limit: 100})
	})
	require.Equal(t, codes.Unknown, status.Code(err))
	require.Equal(t, "search failed: panic", status.Convert(err).Message())
}

// Review finding: bytes that no one can decode (a proposer may include
// garbage) made the whole block fail; the node skips such txs, and so does
// the client now.
func TestServiceClientWithoutGRPCSkipsGarbageTx(t *testing.T) {
	base, txConfig := newSearchNode(t)
	block := &cmttypes.Block{Data: cmttypes.Data{Txs: cmttypes.Txs{{0xff, 0xff, 0xff}, base.txs[0].Tx}}}
	node := &gatewayNode{headerNode: &headerNode{searchNode: base}, last: 9, block: block}
	qc := txtypes.NewServiceClient(client.Context{}.WithTxConfig(txConfig).WithClient(node))
	res, err := qc.GetBlockWithTxs(requestCtx(), &txtypes.GetBlockWithTxsRequest{Height: 8})
	require.NoError(t, err)
	require.Len(t, res.Txs, 1)
	require.Equal(t, uint64(2), res.Pagination.Total)

	// Same as the node-side handler.
	srvRes, err := tx.NewTxServer(client.Context{}.WithTxConfig(txConfig).WithClient(node), nil, nil).
		GetBlockWithTxs(sdk.NewContext(nil, cmtproto.Header{Height: 9}, false, log.NewNopLogger()),
			&txtypes.GetBlockWithTxsRequest{Height: 8})
	require.NoError(t, err)
	require.Equal(t, len(srvRes.Txs), len(res.Txs))
	require.Equal(t, srvRes.Pagination.Total, res.Pagination.Total)
}
