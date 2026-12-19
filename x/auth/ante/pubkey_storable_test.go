package ante_test

import (
	"bytes"
	"crypto/sha256"
	"testing"

	"github.com/stretchr/testify/require"

	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	"github.com/cosmos/cosmos-sdk/crypto/keys/mldsa65"
	kmultisig "github.com/cosmos/cosmos-sdk/crypto/keys/multisig"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1eth"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	"github.com/cosmos/cosmos-sdk/crypto/types/multisig"
	"github.com/cosmos/cosmos-sdk/testutil/testdata"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
)

// oversized is the length of a key that is far too long for every type.
const oversized = 100_000

// unlistedPubKey is a public key of a type that the check does not list.
type unlistedPubKey struct{ Key []byte }

func (*unlistedPubKey) Reset()                             {}
func (*unlistedPubKey) String() string                     { return "unlistedPubKey" }
func (*unlistedPubKey) ProtoMessage()                      {}
func (k *unlistedPubKey) Marshal() ([]byte, error)         { return k.Key, nil }
func (k *unlistedPubKey) Bytes() []byte                    { return k.Key }
func (*unlistedPubKey) VerifySignature(_, _ []byte) bool   { return false }
func (k *unlistedPubKey) Equals(o cryptotypes.PubKey) bool { return bytes.Equal(k.Key, o.Bytes()) }
func (*unlistedPubKey) Type() string                       { return "unlisted" }
func (k *unlistedPubKey) Address() cryptotypes.Address {
	sum := sha256.Sum256(k.Key)
	return sum[:20]
}

func goodSecp256k1() cryptotypes.PubKey {
	return secp256k1.GenPrivKey().PubKey()
}

func goodSecp256k1Keys(n int) []cryptotypes.PubKey {
	keys := make([]cryptotypes.PubKey, n)
	for i := range keys {
		keys[i] = goodSecp256k1()
	}
	return keys
}

// multisigOf returns a 1-of-n multisig key over the given members.
func multisigOf(members ...cryptotypes.PubKey) *kmultisig.LegacyAminoPubKey {
	return kmultisig.NewLegacyAminoPubKey(1, members)
}

// nestedMultisig returns a key of the given number of levels: a secp256k1
// key wrapped in levels-1 multisig keys.
func nestedMultisig(levels int) cryptotypes.PubKey {
	key := goodSecp256k1()
	for i := 1; i < levels; i++ {
		key = multisigOf(key)
	}
	return key
}

// pubKeyTx creates an account without a public key at the address of pk, and
// a transaction from that account that carries pk. With decode set, the
// transaction is encoded and decoded first, as a node receives it.
func pubKeyTx(t *testing.T, suite *AnteTestSuite, pk cryptotypes.PubKey, decode bool) (sdk.Tx, sdk.AccAddress, error) {
	t.Helper()

	addr := sdk.AccAddress(pk.Address())
	suite.accountKeeper.SetAccount(suite.ctx, suite.accountKeeper.NewAccountWithAddress(suite.ctx, addr))

	txBuilder := suite.clientCtx.TxConfig.NewTxBuilder()
	require.NoError(t, txBuilder.SetMsgs(testdata.NewTestMsg(addr)))
	txBuilder.SetGasLimit(testdata.NewTestGasLimit())

	var data signing.SignatureData = &signing.SingleSignatureData{SignMode: signing.SignMode_SIGN_MODE_DIRECT}
	if m, ok := pk.(*kmultisig.LegacyAminoPubKey); ok {
		data = multisig.NewMultisig(len(m.PubKeys))
	}
	require.NoError(t, txBuilder.SetSignatures(signing.SignatureV2{PubKey: pk, Data: data}))

	if !decode {
		return txBuilder.GetTx(), addr, nil
	}
	bz, err := suite.clientCtx.TxConfig.TxEncoder()(txBuilder.GetTx())
	require.NoError(t, err)
	decoded, err := suite.clientCtx.TxConfig.TxDecoder()(bz)
	return decoded, addr, err
}

func runSetPubKey(suite *AnteTestSuite, tx sdk.Tx, simulate bool) error {
	handler := sdk.ChainAnteDecorators(ante.NewSetPubKeyDecorator(suite.accountKeeper))
	_, err := handler(suite.ctx, tx, simulate)
	return err
}

// A key with a member of the wrong length is decoded from a transaction and
// has an address. It must be refused, and the account must stay as it was.
func TestSetPubKey_RefusesKeyOfWrongLength(t *testing.T) {
	cases := map[string]func() cryptotypes.PubKey{
		"secp256k1 member, oversized": func() cryptotypes.PubKey {
			return multisigOf(goodSecp256k1(), &secp256k1.PubKey{Key: make([]byte, oversized)})
		},
		"secp256k1 member, one byte too long": func() cryptotypes.PubKey {
			return multisigOf(goodSecp256k1(), &secp256k1.PubKey{Key: make([]byte, secp256k1.PubKeySize+1)})
		},
		"secp256k1 member, empty": func() cryptotypes.PubKey {
			return multisigOf(goodSecp256k1(), &secp256k1.PubKey{})
		},
		"ed25519 member, oversized": func() cryptotypes.PubKey {
			return multisigOf(goodSecp256k1(), &ed25519.PubKey{Key: make([]byte, oversized)})
		},
		"mldsa65 member, oversized": func() cryptotypes.PubKey {
			return multisigOf(goodSecp256k1(), &mldsa65.PubKey{Key: make([]byte, oversized)})
		},
		"secp256k1eth member, oversized": func() cryptotypes.PubKey {
			return multisigOf(goodSecp256k1(), &secp256k1eth.PubKey{Key: make([]byte, oversized)})
		},
		"oversized member of a nested multisig": func() cryptotypes.PubKey {
			inner := multisigOf(goodSecp256k1(), &secp256k1.PubKey{Key: make([]byte, oversized)})
			return multisigOf(goodSecp256k1(), inner)
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			suite := SetupTestSuite(t, true)
			tx, addr, err := pubKeyTx(t, suite, build(), true)
			require.NoError(t, err, "the transaction must decode: the decoder does not check key lengths")

			err = runSetPubKey(suite, tx, false)
			require.ErrorIs(t, err, sdkerrors.ErrInvalidPubKey)
			require.Nil(t, suite.accountKeeper.GetAccount(suite.ctx, addr).GetPubKey(), "no key may be stored")
		})
	}
}

func TestSetPubKey_RefusesUnlistedKeyType(t *testing.T) {
	suite := SetupTestSuite(t, true)
	tx, addr, err := pubKeyTx(t, suite, &unlistedPubKey{Key: []byte("some key")}, false)
	require.NoError(t, err)

	err = runSetPubKey(suite, tx, false)
	require.ErrorIs(t, err, sdkerrors.ErrInvalidPubKey)
	require.ErrorContains(t, err, "unsupported public key type")
	require.Nil(t, suite.accountKeeper.GetAccount(suite.ctx, addr).GetPubKey(), "no key may be stored")
}

func TestSetPubKey_StoresKeyOfRightLength(t *testing.T) {
	mldsaPriv, err := mldsa65.GenPrivKey()
	require.NoError(t, err)

	cases := map[string]cryptotypes.PubKey{
		"secp256k1":                   goodSecp256k1(),
		"ed25519":                     ed25519.GenPrivKey().PubKey(),
		"multisig of seven secp256k1": multisigOf(goodSecp256k1Keys(7)...),
		"multisig with every listed member type": multisigOf(
			goodSecp256k1(),
			ed25519.GenPrivKey().PubKey(),
			mldsaPriv.PubKey(),
			secp256k1eth.GenPrivKey().PubKey(),
		),
		"nested multisig": multisigOf(goodSecp256k1(), multisigOf(goodSecp256k1Keys(2)...)),
	}
	for name, pk := range cases {
		t.Run(name, func(t *testing.T) {
			suite := SetupTestSuite(t, true)
			tx, addr, err := pubKeyTx(t, suite, pk, true)
			require.NoError(t, err)

			require.NoError(t, runSetPubKey(suite, tx, false))
			stored := suite.accountKeeper.GetAccount(suite.ctx, addr).GetPubKey()
			require.NotNil(t, stored)
			require.True(t, pk.Equals(stored))
		})
	}
}

// A stored key sits one Any inside its account, so it may use one level and
// one value less than a key in a transaction. A key at that limit is stored
// and the account is read back. A key one past it still decodes from a
// transaction, and must be refused: the account that stored it could not be
// decoded again.
func TestSetPubKey_DepthAndCountKeepTheAccountReadable(t *testing.T) {
	maxDepth := codectypes.MaxUnpackAnyRecursionDepth - 1
	maxCount := codectypes.MaxUnpackAnySubCalls - 1

	atLimit := map[string]cryptotypes.PubKey{
		"depth": nestedMultisig(maxDepth),
		"count": multisigOf(goodSecp256k1Keys(maxCount - 1)...),
	}
	for name, pk := range atLimit {
		t.Run(name+" at the limit", func(t *testing.T) {
			suite := SetupTestSuite(t, true)
			tx, addr, err := pubKeyTx(t, suite, pk, true)
			require.NoError(t, err)

			require.NoError(t, runSetPubKey(suite, tx, false))
			stored := suite.accountKeeper.GetAccount(suite.ctx, addr).GetPubKey()
			require.NotNil(t, stored)
			require.True(t, pk.Equals(stored))
		})
	}

	pastLimit := map[string]cryptotypes.PubKey{
		"depth": nestedMultisig(maxDepth + 1),
		"count": multisigOf(goodSecp256k1Keys(maxCount)...),
	}
	for name, pk := range pastLimit {
		t.Run(name+" past the limit", func(t *testing.T) {
			suite := SetupTestSuite(t, true)
			tx, addr, err := pubKeyTx(t, suite, pk, true)
			require.NoError(t, err, "the transaction decoder allows one more than an account can hold")

			err = runSetPubKey(suite, tx, false)
			require.ErrorIs(t, err, sdkerrors.ErrInvalidPubKey)
			require.Nil(t, suite.accountKeeper.GetAccount(suite.ctx, addr).GetPubKey(), "no key may be stored")
		})
	}
}

// Clients simulate with an empty key. A simulation stores nothing, so the
// check does not apply and the simulation must still pass.
func TestSetPubKey_SimulationWithEmptyKey(t *testing.T) {
	suite := SetupTestSuite(t, true)
	_, _, addr := testdata.KeyTestPubAddr()
	suite.accountKeeper.SetAccount(suite.ctx, suite.accountKeeper.NewAccountWithAddress(suite.ctx, addr))

	txBuilder := suite.clientCtx.TxConfig.NewTxBuilder()
	require.NoError(t, txBuilder.SetMsgs(testdata.NewTestMsg(addr)))
	require.NoError(t, txBuilder.SetSignatures(signing.SignatureV2{
		PubKey: &secp256k1.PubKey{},
		Data:   &signing.SingleSignatureData{SignMode: signing.SignMode_SIGN_MODE_DIRECT},
	}))

	require.NoError(t, runSetPubKey(suite, txBuilder.GetTx(), true))
}
