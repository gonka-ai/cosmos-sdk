package ante_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	signingv1beta1 "cosmossdk.io/api/cosmos/tx/signing/v1beta1"

	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	kmultisig "github.com/cosmos/cosmos-sdk/crypto/keys/multisig"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	"github.com/cosmos/cosmos-sdk/testutil/testdata"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
	xauthsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	txsigning "github.com/cosmos/cosmos-sdk/x/tx/signing"
	"github.com/cosmos/cosmos-sdk/x/tx/signing/direct"
)

const (
	aminoMode  = signing.SignMode_SIGN_MODE_LEGACY_AMINO_JSON
	directMode = signing.SignMode_SIGN_MODE_DIRECT
)

// countingAminoHandler is the Amino JSON sign mode handler of the test suite,
// with a count of how many times the sign bytes were rendered.
type countingAminoHandler struct {
	inner   *txsigning.HandlerMap
	renders *int
}

func (h countingAminoHandler) Mode() signingv1beta1.SignMode {
	return signingv1beta1.SignMode_SIGN_MODE_LEGACY_AMINO_JSON
}

func (h countingAminoHandler) GetSignBytes(ctx context.Context, signerData txsigning.SignerData, txData txsigning.TxData) ([]byte, error) {
	*h.renders++
	return h.inner.GetSignBytes(ctx, h.Mode(), signerData, txData)
}

// aminoSizeFixture runs SetPubKeyDecorator and SigVerificationDecorator over
// transactions with real signatures, and counts the Amino JSON renders.
type aminoSizeFixture struct {
	suite    *AnteTestSuite
	handlers *txsigning.HandlerMap
	renders  *int
	nextAcc  uint64
}

func newAminoSizeFixture(t *testing.T) *aminoSizeFixture {
	t.Helper()
	suite := SetupTestSuite(t, true)
	suite.ctx = suite.ctx.WithBlockHeight(1).WithIsReCheckTx(false).WithIsSigverifyTx(true)

	renders := new(int)
	handlers := txsigning.NewHandlerMap(
		&direct.SignModeHandler{},
		countingAminoHandler{inner: suite.clientCtx.TxConfig.SignModeHandler(), renders: renders},
	)
	return &aminoSizeFixture{suite: suite, handlers: handlers, renders: renders, nextAcc: 1000}
}

// run passes the transaction through the two decorators and returns the error
// and the number of Amino JSON renders it caused.
func (f *aminoSizeFixture) run(ctx sdk.Context, tx sdk.Tx, simulate bool, opts ...ante.SigVerificationDecoratorOption) (int, error) {
	handler := sdk.ChainAnteDecorators(
		ante.NewSetPubKeyDecorator(f.suite.accountKeeper),
		ante.NewSigVerificationDecorator(f.suite.accountKeeper, f.handlers, opts...),
	)
	*f.renders = 0
	_, err := handler(ctx, tx, simulate)
	return *f.renders, err
}

// runSigVerificationOnly passes the transaction through
// SigVerificationDecorator alone. SetPubKeyDecorator refuses signature data
// nested deeper than two levels, and the limit must not depend on it.
func (f *aminoSizeFixture) runSigVerificationOnly(ctx sdk.Context, tx sdk.Tx) (int, error) {
	handler := sdk.ChainAnteDecorators(ante.NewSigVerificationDecorator(f.suite.accountKeeper, f.handlers))
	*f.renders = 0
	_, err := handler(ctx, tx, false)
	return *f.renders, err
}

// newAccount stores a new account for the address and returns its number.
func (f *aminoSizeFixture) newAccount(t *testing.T, addr sdk.AccAddress) uint64 {
	t.Helper()
	acc := f.suite.accountKeeper.NewAccountWithAddress(f.suite.ctx, addr)
	f.nextAcc++
	require.NoError(t, acc.SetAccountNumber(f.nextAcc))
	f.suite.accountKeeper.SetAccount(f.suite.ctx, acc)
	return f.nextAcc
}

// signedTx builds a transaction of one message from a new account, signed for
// real with the given mode.
func (f *aminoSizeFixture) signedTx(t *testing.T, mode signing.SignMode, memoLen int, fee sdk.Coins) sdk.Tx {
	t.Helper()
	priv, _, addr := testdata.KeyTestPubAddr()
	accNum := f.newAccount(t, addr)

	f.suite.txBuilder = f.suite.clientCtx.TxConfig.NewTxBuilder()
	require.NoError(t, f.suite.txBuilder.SetMsgs(testdata.NewTestMsg(addr)))
	f.suite.txBuilder.SetMemo(strings.Repeat("m", memoLen))
	f.suite.txBuilder.SetFeeAmount(fee)
	f.suite.txBuilder.SetGasLimit(testdata.NewTestGasLimit())

	tx, err := f.suite.CreateTestTx(f.suite.ctx, []cryptotypes.PrivKey{priv}, []uint64{accNum}, []uint64{0}, f.suite.ctx.ChainID(), mode)
	require.NoError(t, err)
	return tx
}

// signedTxOfSize is signedTx with the memo sized so that the body and the fee
// are exactly want bytes.
func (f *aminoSizeFixture) signedTxOfSize(t *testing.T, mode signing.SignMode, want int) sdk.Tx {
	t.Helper()
	return sizedTx(t, want, func(memoLen int) sdk.Tx {
		return f.signedTx(t, mode, memoLen, testdata.NewTestFeeAmount())
	})
}

// multisigTx builds a transaction from a new 2-of-2 multisig account. One
// member signs with SIGN_MODE_DIRECT and the other with the given mode.
func (f *aminoSizeFixture) multisigTx(t *testing.T, secondMode signing.SignMode, memoLen int) sdk.Tx {
	t.Helper()
	priv1, pub1, _ := testdata.KeyTestPubAddr()
	priv2, pub2, _ := testdata.KeyTestPubAddr()
	privs := []cryptotypes.PrivKey{priv1, priv2}
	modes := []signing.SignMode{directMode, secondMode}

	multiPK := kmultisig.NewLegacyAminoPubKey(2, []cryptotypes.PubKey{pub1, pub2})
	addr := sdk.AccAddress(multiPK.Address())
	accNum := f.newAccount(t, addr)

	builder := f.suite.clientCtx.TxConfig.NewTxBuilder()
	require.NoError(t, builder.SetMsgs(testdata.NewTestMsg(addr)))
	builder.SetMemo(strings.Repeat("m", memoLen))
	builder.SetFeeAmount(testdata.NewTestFeeAmount())
	builder.SetGasLimit(testdata.NewTestGasLimit())

	bits := cryptotypes.NewCompactBitArray(2)
	require.True(t, bits.SetIndex(0, true))
	require.True(t, bits.SetIndex(1, true))
	setSignatures := func(sigs [][]byte) {
		data := &signing.MultiSignatureData{BitArray: bits}
		for i, mode := range modes {
			data.Signatures = append(data.Signatures, &signing.SingleSignatureData{SignMode: mode, Signature: sigs[i]})
		}
		require.NoError(t, builder.SetSignatures(signing.SignatureV2{PubKey: multiPK, Data: data, Sequence: 0}))
	}

	// The SIGN_MODE_DIRECT sign bytes cover the signer infos, so the modes
	// are set first, with empty signatures, and the members sign after that.
	setSignatures([][]byte{nil, nil})
	signerData := xauthsigning.SignerData{
		Address:       addr.String(),
		ChainID:       f.suite.ctx.ChainID(),
		AccountNumber: accNum,
		Sequence:      0,
		PubKey:        multiPK,
	}
	sigs := make([][]byte, len(privs))
	for i, priv := range privs {
		signBytes, err := xauthsigning.GetSignBytesAdapter(f.suite.ctx, f.suite.clientCtx.TxConfig.SignModeHandler(), modes[i], signerData, builder.GetTx())
		require.NoError(t, err)
		sigs[i], err = priv.Sign(signBytes)
		require.NoError(t, err)
	}
	setSignatures(sigs)
	return builder.GetTx()
}

// sizedTx calls build with different memo lengths until the body and the fee
// of the transaction are exactly want bytes.
func sizedTx(t *testing.T, want int, build func(memoLen int) sdk.Tx) sdk.Tx {
	t.Helper()
	memoLen := 0
	for range 8 {
		tx := build(memoLen)
		got := signedSize(t, tx)
		if got == want {
			return tx
		}
		memoLen += want - got
		require.GreaterOrEqual(t, memoLen, 0, "the transaction is larger than %d bytes with an empty memo", want)
	}
	t.Fatalf("no memo length gives a body and fee of %d bytes", want)
	return nil
}

// signedSize is the size of the body and the fee, computed here from the
// protobuf transaction and not with the code under test.
func signedSize(t *testing.T, tx sdk.Tx) int {
	t.Helper()
	protoTx, ok := tx.(interface{ GetProtoTx() *txtypes.Tx })
	require.True(t, ok)
	raw := protoTx.GetProtoTx()
	return raw.Body.Size() + raw.AuthInfo.Fee.Size()
}

func TestAminoJSONSignedSizeLimit(t *testing.T) {
	const limit = ante.DefaultMaxAminoJSONSignedBytes

	t.Run("amino at the limit verifies", func(t *testing.T) {
		f := newAminoSizeFixture(t)
		tx := f.signedTxOfSize(t, aminoMode, limit)
		renders, err := f.run(f.suite.ctx, tx, false)
		require.NoError(t, err)
		require.Equal(t, 1, renders)
	})

	t.Run("amino one byte over the limit is refused before any render", func(t *testing.T) {
		f := newAminoSizeFixture(t)
		tx := f.signedTxOfSize(t, aminoMode, limit+1)
		renders, err := f.run(f.suite.ctx, tx, false)
		require.ErrorIs(t, err, sdkerrors.ErrTxTooLarge)
		require.Zero(t, renders)
	})

	t.Run("direct over the limit verifies", func(t *testing.T) {
		f := newAminoSizeFixture(t)
		tx := f.signedTxOfSize(t, directMode, 4*limit)
		renders, err := f.run(f.suite.ctx, tx, false)
		require.NoError(t, err)
		require.Zero(t, renders)
	})

	t.Run("amino over the limit is refused in simulation and on recheck", func(t *testing.T) {
		f := newAminoSizeFixture(t)
		tx := f.signedTxOfSize(t, aminoMode, limit+1)

		_, err := f.run(f.suite.ctx, tx, true)
		require.ErrorIs(t, err, sdkerrors.ErrTxTooLarge)

		_, err = f.run(f.suite.ctx.WithIsReCheckTx(true), tx, false)
		require.ErrorIs(t, err, sdkerrors.ErrTxTooLarge)
	})

	t.Run("the fee is counted", func(t *testing.T) {
		f := newAminoSizeFixture(t)
		coins := make([]sdk.Coin, 3000)
		for i := range coins {
			coins[i] = sdk.NewInt64Coin(fmt.Sprintf("denom%04d", i), 1)
		}
		tx := f.signedTx(t, aminoMode, 0, sdk.NewCoins(coins...))

		protoTx := tx.(interface{ GetProtoTx() *txtypes.Tx }).GetProtoTx()
		require.Less(t, protoTx.Body.Size(), 1024, "the body alone is far under the limit")
		require.Greater(t, signedSize(t, tx), limit)

		renders, err := f.run(f.suite.ctx, tx, false)
		require.ErrorIs(t, err, sdkerrors.ErrTxTooLarge)
		require.Zero(t, renders)

		// The same transaction is valid when the limit is removed, so the
		// refusal above comes from the fee and nothing else.
		renders, err = f.run(f.suite.ctx, tx, false, ante.WithMaxAminoJSONSignedBytes(0))
		require.NoError(t, err)
		require.Equal(t, 1, renders)
	})

	t.Run("multisig with one amino member at the limit verifies", func(t *testing.T) {
		f := newAminoSizeFixture(t)
		tx := sizedTx(t, limit, func(memoLen int) sdk.Tx { return f.multisigTx(t, aminoMode, memoLen) })
		renders, err := f.run(f.suite.ctx, tx, false)
		require.NoError(t, err)
		require.Equal(t, 1, renders)
	})

	t.Run("multisig with one amino member over the limit is refused", func(t *testing.T) {
		f := newAminoSizeFixture(t)
		tx := sizedTx(t, limit+1, func(memoLen int) sdk.Tx { return f.multisigTx(t, aminoMode, memoLen) })
		renders, err := f.run(f.suite.ctx, tx, false)
		require.ErrorIs(t, err, sdkerrors.ErrTxTooLarge)
		require.Zero(t, renders)
	})

	t.Run("multisig with direct members over the limit verifies", func(t *testing.T) {
		f := newAminoSizeFixture(t)
		tx := sizedTx(t, limit+1, func(memoLen int) sdk.Tx { return f.multisigTx(t, directMode, memoLen) })
		renders, err := f.run(f.suite.ctx, tx, false)
		require.NoError(t, err)
		require.Zero(t, renders)
	})

	t.Run("the limit can be set", func(t *testing.T) {
		f := newAminoSizeFixture(t)
		opt := ante.WithMaxAminoJSONSignedBytes(1024)

		renders, err := f.run(f.suite.ctx, f.signedTxOfSize(t, aminoMode, 1024), false, opt)
		require.NoError(t, err)
		require.Equal(t, 1, renders)

		renders, err = f.run(f.suite.ctx, f.signedTxOfSize(t, aminoMode, 1025), false, opt)
		require.ErrorIs(t, err, sdkerrors.ErrTxTooLarge)
		require.Zero(t, renders)
	})

	t.Run("zero or less removes the limit", func(t *testing.T) {
		f := newAminoSizeFixture(t)
		for _, maxBytes := range []int{0, -1} {
			tx := f.signedTxOfSize(t, aminoMode, 4*limit)
			renders, err := f.run(f.suite.ctx, tx, false, ante.WithMaxAminoJSONSignedBytes(maxBytes))
			require.NoError(t, err)
			require.Equal(t, 1, renders)
		}
	})
}

// nestedSignatureData returns signature data whose single signature, of the
// given mode, sits at the given depth. Depth 1 is a single signature.
func nestedSignatureData(mode signing.SignMode, depth int) signing.SignatureData {
	var data signing.SignatureData = &signing.SingleSignatureData{SignMode: mode, Signature: make([]byte, 64)}
	for range depth - 1 {
		bits := cryptotypes.NewCompactBitArray(1)
		bits.SetIndex(0, true)
		data = &signing.MultiSignatureData{BitArray: bits, Signatures: []signing.SignatureData{data}}
	}
	return data
}

func TestAminoJSONSignedSizeLimitNesting(t *testing.T) {
	maxDepth := codectypes.MaxUnpackAnyRecursionDepth
	limit := ante.DefaultMaxAminoJSONSignedBytes

	build := func(t *testing.T, f *aminoSizeFixture, depth, size int) sdk.Tx {
		t.Helper()
		_, pub, addr := testdata.KeyTestPubAddr()
		f.newAccount(t, addr)
		return sizedTx(t, size, func(memoLen int) sdk.Tx {
			builder := f.suite.clientCtx.TxConfig.NewTxBuilder()
			require.NoError(t, builder.SetMsgs(testdata.NewTestMsg(addr)))
			builder.SetMemo(strings.Repeat("m", memoLen))
			builder.SetFeeAmount(testdata.NewTestFeeAmount())
			builder.SetGasLimit(testdata.NewTestGasLimit())
			require.NoError(t, builder.SetSignatures(signing.SignatureV2{
				PubKey: pub, Data: nestedSignatureData(aminoMode, depth), Sequence: 0,
			}))
			return builder.GetTx()
		})
	}

	t.Run("an amino signature at the deepest level is found", func(t *testing.T) {
		f := newAminoSizeFixture(t)
		renders, err := f.runSigVerificationOnly(f.suite.ctx, build(t, f, maxDepth, limit+1))
		require.ErrorIs(t, err, sdkerrors.ErrTxTooLarge)
		require.Zero(t, renders)
	})

	t.Run("signature data nested deeper is refused", func(t *testing.T) {
		f := newAminoSizeFixture(t)
		renders, err := f.runSigVerificationOnly(f.suite.ctx, build(t, f, maxDepth+1, 1024))
		require.ErrorIs(t, err, sdkerrors.ErrInvalidRequest)
		require.ErrorContains(t, err, "nested deeper")
		require.Zero(t, renders)
	})
}
