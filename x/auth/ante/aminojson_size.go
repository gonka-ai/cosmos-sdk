package ante

import (
	errorsmod "cosmossdk.io/errors"

	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
)

// DefaultMaxAminoJSONSignedBytes is the default limit on the body and the fee
// of a transaction that has a SIGN_MODE_LEGACY_AMINO_JSON signature.
//
// A hardware wallet signs this mode, and what it signs (a transfer, a
// delegation, a vote) is a few kilobytes.
const DefaultMaxAminoJSONSignedBytes = 32 * 1024

// checkAminoJSONSignedSize refuses a transaction that has a
// SIGN_MODE_LEGACY_AMINO_JSON signature and whose body and fee together are
// larger than maxBytes. A maxBytes of zero or less means no limit.
//
// To verify such a signature the node renders the messages, the memo and the
// fee as sorted JSON, once for every signature of that mode, a multisig member
// included. The limit bounds that work for one transaction. It runs before the
// first render, and on every execution mode, so a transaction is valid or not
// by its bytes alone.
//
// The size is taken from the transaction and not from the context, so the
// check does not depend on the caller having set the transaction bytes.
func checkAminoJSONSignedSize(tx sdk.Tx, sigs []signing.SignatureV2, maxBytes int) error {
	if maxBytes <= 0 {
		return nil
	}

	amino := false
	for _, sig := range sigs {
		found, err := hasAminoJSONSignature(sig.Data, 1)
		if err != nil {
			return err
		}
		if found {
			amino = true
			break
		}
	}
	if !amino {
		return nil
	}

	size, err := aminoJSONSignedSize(tx)
	if err != nil {
		return err
	}
	if size > maxBytes {
		return errorsmod.Wrapf(sdkerrors.ErrTxTooLarge,
			"the body and fee of a transaction signed with %s are %d bytes, the limit is %d; sign it with %s",
			signing.SignMode_SIGN_MODE_LEGACY_AMINO_JSON, size, maxBytes, signing.SignMode_SIGN_MODE_DIRECT)
	}
	return nil
}

// hasAminoJSONSignature reports whether the signature data, or any signature
// inside it when it is a multisignature, uses SIGN_MODE_LEGACY_AMINO_JSON.
//
// Signature data follows the shape of the public key it is verified against,
// and a public key nested deeper than MaxUnpackAnyRecursionDepth cannot be
// decoded. Signature data nested deeper than that can never verify, so it is
// refused here and the walk stays bounded.
func hasAminoJSONSignature(data signing.SignatureData, depth int) (bool, error) {
	if depth > codectypes.MaxUnpackAnyRecursionDepth {
		return false, errorsmod.Wrapf(sdkerrors.ErrInvalidRequest,
			"signature data is nested deeper than %d", codectypes.MaxUnpackAnyRecursionDepth)
	}

	switch d := data.(type) {
	case *signing.SingleSignatureData:
		return d != nil && d.SignMode == signing.SignMode_SIGN_MODE_LEGACY_AMINO_JSON, nil
	case *signing.MultiSignatureData:
		if d == nil {
			return false, nil
		}
		for _, sub := range d.Signatures {
			found, err := hasAminoJSONSignature(sub, depth+1)
			if err != nil || found {
				return found, err
			}
		}
		return false, nil
	default:
		// Signature verification renders nothing for data of another type:
		// it returns an error.
		return false, nil
	}
}

// aminoJSONSignedSize returns the size in bytes of what the Amino JSON sign
// bytes are rendered from: the body, which holds the messages and the memo,
// and the fee. The signer infos and the signatures are not rendered and are
// not counted, so the size of the public keys does not use up the limit.
func aminoJSONSignedSize(tx sdk.Tx) (int, error) {
	protoTx, ok := tx.(interface{ GetProtoTx() *txtypes.Tx })
	if !ok {
		return 0, errorsmod.Wrapf(sdkerrors.ErrTxDecode,
			"cannot measure a %T signed with %s", tx, signing.SignMode_SIGN_MODE_LEGACY_AMINO_JSON)
	}
	raw := protoTx.GetProtoTx()
	if raw == nil || raw.Body == nil || raw.AuthInfo == nil {
		return 0, errorsmod.Wrap(sdkerrors.ErrTxDecode, "transaction has no body or no auth info")
	}

	size := raw.Body.Size()
	if raw.AuthInfo.Fee != nil {
		size += raw.AuthInfo.Fee.Size()
	}
	return size, nil
}
