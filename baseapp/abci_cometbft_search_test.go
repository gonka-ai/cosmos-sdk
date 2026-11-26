package baseapp_test

import (
	"context"
	"net"
	"sync/atomic"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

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

func (n *cometNode) Header(_ context.Context, h *int64) (*coretypes.ResultHeader, error) {
	n.calls.Add(1)
	return &coretypes.ResultHeader{Header: &cmttypes.Header{Height: 1}}, nil
}

func registerCometServices(t *testing.T, suite *BaseAppSuite, node *cometNode) client.Context {
	t.Helper()
	clientCtx := client.Context{}.WithClient(node).WithTxConfig(suite.txConfig).WithInterfaceRegistry(suite.cdc.InterfaceRegistry())
	router := suite.baseApp.GRPCQueryRouter()
	authtx.RegisterTxService(router, clientCtx, suite.baseApp.Simulate, suite.cdc.InterfaceRegistry())
	cmtservice.RegisterTendermintService(clientCtx, router, suite.cdc.InterfaceRegistry(), suite.baseApp.Query)
	return clientCtx
}

// Over ABCI a query runs under CometBFT's lock on the application connection,
// which consensus shares. Tx service methods that search the CometBFT tx index
// or decode a whole block are refused there and keep working over gRPC and
// REST. Single-object lookups stay available over ABCI.
func TestABCI_QueryDoesNotServeCometBFTSearchMethods(t *testing.T) {
	suite := storeQuerySuite(t, nil)
	finalize(t, suite, 1, true)
	node := &cometNode{}
	registerCometServices(t, suite, node)
	router := suite.baseApp.GRPCQueryRouter()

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
		"/cosmos.tx.v1beta1.Service/GetBlockWithTxs": &txtypes.GetBlockWithTxsRequest{Height: 1},
	} {
		res := query(path, msg)
		require.Equal(t, sdkerrors.ErrUnknownRequest.ABCICode(), res.Code, "%s: %s", path, res.Log)
		require.Contains(t, res.Log, "gRPC and REST only", path)
		require.Empty(t, res.Value)
	}
	require.Zero(t, node.calls.Load(), "CometBFT was called from an ABCI query")

	// GetTx is one tx by hash plus its header: clients (Gonka's query fallback
	// over CometBFT RPC) poll it over ABCI, so it stays available.
	res := query("/cosmos.tx.v1beta1.Service/GetTx", &txtypes.GetTxRequest{Hash: "00"})
	require.NotContains(t, res.Log, "gRPC and REST only")
	require.Equal(t, int32(2), node.calls.Load(), "GetTx should make one Tx and one Header call")

	// Tx service methods that stay inside the app still answer over ABCI.
	res = query("/cosmos.tx.v1beta1.Service/TxDecode", &txtypes.TxDecodeRequest{TxBytes: []byte{}})
	require.NotEqual(t, sdkerrors.ErrUnknownRequest.ABCICode(), res.Code, res.Log)

	// Single-object tendermint service lookups stay available over ABCI: the
	// SDK client and CLI (autocli "comet" commands, testutil/network) use them.
	res = query("/cosmos.base.tendermint.v1beta1.Service/GetLatestBlock", &cmtservice.GetLatestBlockRequest{})
	require.Equal(t, uint32(0), res.Code, res.Log)
	require.Equal(t, int32(3), node.calls.Load())
}

// The refused methods keep working through BaseApp's real gRPC server path
// (RegisterGRPCServer), which does not go through BaseApp.Query.
func TestGRPCServerServesCometBFTSearchMethods(t *testing.T) {
	suite := storeQuerySuite(t, nil)
	finalize(t, suite, 1, true)
	node := &cometNode{}
	registerCometServices(t, suite, node)

	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	suite.baseApp.RegisterGRPCServer(srv)
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()

	txc := txtypes.NewServiceClient(conn)
	_, err = txc.GetTxsEvent(context.Background(), &txtypes.GetTxsEventRequest{Query: "tx.height>0"})
	require.NoError(t, err)
	require.Equal(t, int32(1), node.calls.Load(), "GetTxsEvent did not reach CometBFT over gRPC")

	_, err = txc.GetBlockWithTxs(context.Background(), &txtypes.GetBlockWithTxsRequest{Height: 1})
	if err != nil {
		require.NotContains(t, err.Error(), "gRPC and REST only")
	}
	require.Greater(t, node.calls.Load(), int32(1), "GetBlockWithTxs did not reach CometBFT over gRPC")
}
