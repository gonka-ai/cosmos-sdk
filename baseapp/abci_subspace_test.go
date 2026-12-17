package baseapp_test

import (
	"context"
	"fmt"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/stretchr/testify/require"

	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/client/grpc/cmtservice"
	storetypes "github.com/cosmos/cosmos-sdk/store/v2/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
)

func storeKeys(prefix string, n int) []string {
	keys := make([]string, 0, n)
	for i := 0; i < n; i++ {
		keys = append(keys, fmt.Sprintf("%s%03d", prefix, i))
	}
	return keys
}

func requireSubspaceRefused(t *testing.T, res *abci.ResponseQuery, path string) {
	t.Helper()
	require.Equal(t, sdkerrors.ErrUnknownRequest.ABCICode(), res.Code, "%s: %s", path, res.Log)
	require.Contains(t, res.Log, "store subspace queries are not supported")
	require.Empty(t, res.Value)
}

// store/<name>/subspace is never served. It would read the live store with no
// gas meter and build the whole answer in memory under the ABCI lock.
func TestABCI_QueryStoreSubspaceRefused(t *testing.T) {
	// No query gas limit: the refusal must not depend on it.
	suite := storeQuerySuite(t, map[int64][]string{1: storeKeys("p/", 10)}, baseapp.SetQueryGasLimit(0))
	finalize(t, suite, 1, true)

	// The data is there: the store itself would still answer.
	direct, err := suite.baseApp.CommitMultiStore().(storetypes.Queryable).Query(
		&storetypes.RequestQuery{Path: "/key1/subspace", Data: []byte("p/"), Height: 1})
	require.NoError(t, err)
	require.NotEmpty(t, direct.Value)

	for _, req := range []*abci.RequestQuery{
		{Path: "/store/key1/subspace", Data: []byte("p/")},
		{Path: "store/key1/subspace", Data: []byte("p/")},
		{Path: "/store/key1/subspace", Data: []byte("p/"), Height: 1},
		{Path: "/store/key1/subspace", Data: []byte("p/"), Height: 1, Prove: true},
		{Path: "/store/key1/subspace/extra", Data: []byte("p/")},
		{Path: "/store/key1/subspace"},                        // empty prefix
		{Path: "/store/nostore/subspace", Data: []byte("p/")}, // unknown store
	} {
		res, err := suite.baseApp.Query(context.TODO(), req)
		require.NoError(t, err)
		requireSubspaceRefused(t, res, req.Path)
	}

	// Other store queries are not affected.
	res, err := suite.baseApp.Query(context.TODO(), &abci.RequestQuery{Path: "/store/key1/key", Data: []byte("p/000")})
	require.NoError(t, err)
	require.Equal(t, uint32(0), res.Code, res.Log)
	require.Equal(t, []byte("v-p/000"), res.Value)
}

// The REST and gRPC ABCIQuery service hands the request to BaseApp.Query, so
// it refuses subspace queries too.
func TestABCI_QueryStoreSubspaceRefusedViaGRPCService(t *testing.T) {
	suite := storeQuerySuite(t, map[int64][]string{1: storeKeys("p/", 10)})
	finalize(t, suite, 1, true)

	req := &cmtservice.ABCIQueryRequest{Path: "/store/key1/subspace", Data: []byte("p/")}
	res, err := cmtservice.NewQueryServer(client.Context{}, nil, suite.baseApp.Query).ABCIQuery(context.TODO(), req)
	require.NoError(t, err)
	require.Equal(t, sdkerrors.ErrUnknownRequest.ABCICode(), res.Code, res.Log)
	require.Empty(t, res.Value)
}

// queryableCMS is a CommitMultiStore that still answers store queries but is
// not a *rootmulti.Store. Subspace is refused before the store is asked.
type queryableCMS struct{ storetypes.CommitMultiStore }

func (c queryableCMS) Query(req *storetypes.RequestQuery) (*storetypes.ResponseQuery, error) {
	return c.CommitMultiStore.(storetypes.Queryable).Query(req)
}

func TestABCI_QueryStoreSubspaceRefusedForCustomCMS(t *testing.T) {
	suite := storeQuerySuite(t, map[int64][]string{1: {"p/a", "p/b"}}, func(app *baseapp.BaseApp) {
		app.SetCMS(queryableCMS{app.CommitMultiStore()})
	})
	finalize(t, suite, 1, true)

	res, err := suite.baseApp.Query(context.TODO(), &abci.RequestQuery{Path: "/store/key1/subspace", Data: []byte("p/")})
	require.NoError(t, err)
	requireSubspaceRefused(t, res, "/store/key1/subspace")
}
