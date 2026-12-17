package baseapp_test

import (
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/stretchr/testify/require"

	"github.com/cosmos/cosmos-sdk/baseapp"
	baseapptestutil "github.com/cosmos/cosmos-sdk/baseapp/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// storeQuerySuite returns a BaseApp whose FinalizeBlock writes the given keys
// to capKey1 at each height, after InitChain.
func storeQuerySuite(t *testing.T, writes map[int64][]string, opts ...func(*baseapp.BaseApp)) *BaseAppSuite {
	t.Helper()
	anteOpt := func(bapp *baseapp.BaseApp) {
		bapp.SetAnteHandler(func(ctx sdk.Context, tx sdk.Tx, simulate bool) (sdk.Context, error) {
			if !simulate && ctx.ExecMode() == sdk.ExecModeFinalize {
				for _, k := range writes[ctx.BlockHeight()] {
					ctx.KVStore(capKey1).Set([]byte(k), []byte("v-"+k))
				}
			}
			return ctx, nil
		})
	}
	suite := NewBaseAppSuite(t, append([]func(*baseapp.BaseApp){anteOpt}, opts...)...)
	baseapptestutil.RegisterCounterServer(suite.baseApp.MsgServiceRouter(), CounterServerImplGasMeterOnly{})
	_, err := suite.baseApp.InitChain(&abci.RequestInitChain{ConsensusParams: &cmtproto.ConsensusParams{}})
	require.NoError(t, err)
	return suite
}

// finalize runs FinalizeBlock with one counter tx at height and, if commit is
// set, commits it.
func finalize(t *testing.T, suite *BaseAppSuite, height int64, commit bool) {
	t.Helper()
	bz, err := suite.txConfig.TxEncoder()(newTxCounter(t, suite.txConfig, height, 0))
	require.NoError(t, err)
	_, err = suite.baseApp.FinalizeBlock(&abci.RequestFinalizeBlock{Height: height, Txs: [][]byte{bz}})
	require.NoError(t, err)
	if commit {
		_, err = suite.baseApp.Commit()
		require.NoError(t, err)
	}
}
