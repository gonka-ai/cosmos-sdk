package baseapp_test

import (
	"context"
	"sync/atomic"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"

	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/client/grpc/cmtservice"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	authtx "github.com/cosmos/cosmos-sdk/x/auth/tx"
)

// cometNode counts every call that reaches CometBFT.
type cometNode struct {
	client.CometRPC
	calls atomic.Int32
}

func (n *cometNode) TxSearch(context.Context, string, bool, *int, *int, string) (*coretypes.ResultTxSearch, error) {
	n.calls.Add(1)
	return &coretypes.ResultTxSearch{}, nil
}

func (n *cometNode) Tx(context.Context, []byte, bool) (*coretypes.ResultTx, error) {
	n.calls.Add(1)
	return &coretypes.ResultTx{}, nil
}

func (n *cometNode) Block(_ context.Context, h *int64) (*coretypes.ResultBlock, error) {
	n.calls.Add(1)
	return &coretypes.ResultBlock{Block: &cmttypes.Block{Header: cmttypes.Header{Height: 1}}}, nil
}

func (n *cometNode) Validators(context.Context, *int64, *int, *int) (*coretypes.ResultValidators, error) {
	n.calls.Add(1)
	return &coretypes.ResultValidators{}, nil
}

func (n *cometNode) Status(context.Context) (*coretypes.ResultStatus, error) {
	n.calls.Add(1)
	return &coretypes.ResultStatus{}, nil
}

// Over ABCI a query runs under CometBFT's lock on the application connection,
// which consensus shares. Tx service methods that search the CometBFT tx index
// or load whole blocks are refused there and keep working over gRPC and REST.
func TestABCI_QueryDoesNotServeCometBFTSearchMethods(t *testing.T) {
	suite := storeQuerySuite(t, nil)
	finalize(t, suite, 1, true)

	node := &cometNode{}
	clientCtx := client.Context{}.WithClient(node).WithTxConfig(suite.txConfig).WithInterfaceRegistry(suite.cdc.InterfaceRegistry())
	router := suite.baseApp.GRPCQueryRouter()
	authtx.RegisterTxService(router, clientCtx, suite.baseApp.Simulate, suite.cdc.InterfaceRegistry())
	cmtservice.RegisterTendermintService(clientCtx, router, suite.cdc.InterfaceRegistry(), suite.baseApp.Query)

	query := func(path string, msg proto.Message) *abci.ResponseQuery {
		t.Helper()
		require.NotNil(t, router.Route(path), "%s is not registered on the query router", path)
		data, err := proto.Marshal(msg)
		require.NoError(t, err)
		res, err := suite.baseApp.Query(context.TODO(), &abci.RequestQuery{Path: path, Data: data})
		require.NoError(t, err)
		return res
	}

	for path, msg := range map[string]proto.Message{
		"/cosmos.tx.v1beta1.Service/GetTxsEvent":     &txtypes.GetTxsEventRequest{Query: "tx.height>0"},
		"/cosmos.tx.v1beta1.Service/GetTx":           &txtypes.GetTxRequest{Hash: "00"},
		"/cosmos.tx.v1beta1.Service/GetBlockWithTxs": &txtypes.GetBlockWithTxsRequest{Height: 1},
	} {
		res := query(path, msg)
		require.Equal(t, sdkerrors.ErrUnknownRequest.ABCICode(), res.Code, "%s: %s", path, res.Log)
		require.Contains(t, res.Log, "gRPC and REST only", path)
		require.Empty(t, res.Value)
	}
	require.Zero(t, node.calls.Load(), "CometBFT was called from an ABCI query")

	// Tx service methods that stay inside the app still answer over ABCI.
	res := query("/cosmos.tx.v1beta1.Service/TxDecode", &txtypes.TxDecodeRequest{TxBytes: []byte{}})
	require.NotEqual(t, sdkerrors.ErrUnknownRequest.ABCICode(), res.Code, res.Log)

	// Single-object tendermint service lookups stay available over ABCI: the
	// SDK client and CLI (autocli "comet" commands, testutil/network) use them.
	res = query("/cosmos.base.tendermint.v1beta1.Service/GetLatestBlock", &cmtservice.GetLatestBlockRequest{})
	require.Equal(t, uint32(0), res.Code, res.Log)
	require.Equal(t, int32(1), node.calls.Load())

	// The refused methods still answer through the gRPC server path.
	_, err := authtx.NewTxServer(clientCtx, suite.baseApp.Simulate, suite.cdc.InterfaceRegistry()).
		GetTxsEvent(context.TODO(), &txtypes.GetTxsEventRequest{Query: "tx.height>0"})
	require.NoError(t, err)
	require.Equal(t, int32(2), node.calls.Load())
}
