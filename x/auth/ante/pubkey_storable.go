package ante

import (
	mldsa "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtsecp256k1eth "github.com/cometbft/cometbft/crypto/secp256k1eth"

	errorsmod "cosmossdk.io/errors"

	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	"github.com/cosmos/cosmos-sdk/crypto/keys/mldsa65"
	kmultisig "github.com/cosmos/cosmos-sdk/crypto/keys/multisig"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1eth"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256r1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
)

// checkStorablePubKey refuses a public key that an account must not store.
//
// The protobuf decoding of a key does not check its length. The length is
// checked when a key signs or gives its address, and inside a multisig key
// that happens only for the members that signed. This check covers every
// member before the key is stored.
//
// Every key, at every level of a multisig key, must be of a type listed here
// and have the exact length of that type. A type that is not listed is
// refused, because its length is not known.
//
// The depth and the number of keys are held to what can be read back. An
// account is stored as an Any that holds the key as an Any, and reading it
// allows MaxUnpackAnyRecursionDepth levels and MaxUnpackAnySubCalls values in
// all. The account takes one of each, so the key may take one less. A
// transaction may carry a key that uses the whole allowance; an account that
// stored it could not be decoded again.
func checkStorablePubKey(pk cryptotypes.PubKey) error {
	keys := 0
	return walkStorablePubKey(pk, 1, &keys)
}

func walkStorablePubKey(pk cryptotypes.PubKey, depth int, keys *int) error {
	// Both limits are variables that an application may set, so they are
	// read here and not kept as constants. A multisig key and each of its
	// members count as one key each.
	maxDepth := codectypes.MaxUnpackAnyRecursionDepth - 1
	maxKeys := codectypes.MaxUnpackAnySubCalls - 1

	if depth > maxDepth {
		return errorsmod.Wrapf(sdkerrors.ErrInvalidPubKey,
			"public key is nested deeper than %d", maxDepth)
	}
	*keys++
	if *keys > maxKeys {
		return errorsmod.Wrapf(sdkerrors.ErrInvalidPubKey,
			"public key holds more than %d keys", maxKeys)
	}

	switch key := pk.(type) {
	case *secp256k1.PubKey:
		return checkPubKeyLen(key, len(key.Key), secp256k1.PubKeySize)
	case *ed25519.PubKey:
		return checkPubKeyLen(key, len(key.Key), ed25519.PubKeySize)
	case *secp256k1eth.PubKey:
		return checkPubKeyLen(key, len(key.Key), cmtsecp256k1eth.PubKeySize)
	case *mldsa65.PubKey:
		return checkPubKeyLen(key, len(key.Key), mldsa.PubKeySize)
	case *secp256r1.PubKey:
		// The length of this type is checked when it is decoded.
		if key.Key == nil {
			return errorsmod.Wrap(sdkerrors.ErrInvalidPubKey, "secp256r1 public key is empty")
		}
		return nil
	case *kmultisig.LegacyAminoPubKey:
		for _, member := range key.PubKeys {
			if member == nil {
				return errorsmod.Wrap(sdkerrors.ErrInvalidPubKey, "multisig public key has an empty member")
			}
			sub, ok := member.GetCachedValue().(cryptotypes.PubKey)
			if !ok {
				return errorsmod.Wrap(sdkerrors.ErrInvalidPubKey, "multisig public key has a member that is not a public key")
			}
			if err := walkStorablePubKey(sub, depth+1, keys); err != nil {
				return err
			}
		}
		return nil
	default:
		return errorsmod.Wrapf(sdkerrors.ErrInvalidPubKey, "unsupported public key type %T", pk)
	}
}

func checkPubKeyLen(pk cryptotypes.PubKey, got, want int) error {
	if got != want {
		return errorsmod.Wrapf(sdkerrors.ErrInvalidPubKey,
			"%s public key is %d bytes, expected %d", pk.Type(), got, want)
	}
	return nil
}
