package tx

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	errorsmod "cosmossdk.io/errors"

	"github.com/cosmos/cosmos-sdk/codec"
	codectestutil "github.com/cosmos/cosmos-sdk/codec/testutil"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/std"
	"github.com/cosmos/cosmos-sdk/testutil/testdata"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
)

// abciQueryError must give the code and message a client saw for a handler
// error that went BaseApp (gRPCErrorToSDKError, QueryResult) -> client
// (sdkErrorToGRPCError).
func TestABCIQueryErrorMatchesABCIRoute(t *testing.T) {
	for _, tc := range []struct {
		in   error
		code codes.Code
		msg  string
	}{
		{grpcstatus.Error(codes.InvalidArgument, "bad"), codes.InvalidArgument, "rpc error: code = InvalidArgument desc = bad: invalid request"},
		{grpcstatus.Error(codes.FailedPrecondition, "pre"), codes.InvalidArgument, "rpc error: code = FailedPrecondition desc = pre: invalid request"},
		{grpcstatus.Error(codes.NotFound, "nf"), codes.NotFound, "rpc error: code = NotFound desc = nf: key not found"},
		{grpcstatus.Error(codes.Unauthenticated, "who"), codes.Unauthenticated, "rpc error: code = Unauthenticated desc = who: unauthorized"},
		{grpcstatus.Error(codes.Internal, "boom"), codes.Unknown, "rpc error: code = Internal desc = boom: unknown request"},
		{errorsmod.Wrap(sdkerrors.ErrInvalidHeight, "h"), codes.Unknown, "h: invalid height: unknown request"},
		{errors.New("plain"), codes.InvalidArgument, "plain: invalid request"},
	} {
		got := abciQueryError(tc.in)
		require.Equal(t, tc.code, grpcstatus.Code(got), tc.in.Error())
		require.Equal(t, tc.msg, grpcstatus.Convert(got).Message(), tc.in.Error())
	}
}

// isUnknownTypeURL matches error text. Pin it to the errors the codec returns
// today, so a reworded upstream message fails here instead of silently
// turning an unknown-type error into a skipped tx.
func TestIsUnknownTypeURLMatchesCodecErrors(t *testing.T) {
	full := codectestutil.CodecOptions{}.NewInterfaceRegistry()
	std.RegisterInterfaces(full)
	testdata.RegisterInterfaces(full)
	fullConfig := NewTxConfig(codec.NewProtoCodec(full), DefaultSignModes)
	b := fullConfig.NewTxBuilder()
	require.NoError(t, b.SetMsgs(&testdata.TestMsg{Signers: []string{"cosmos1qypqxpq9qcrsszg2pvxq6rs0zqg3yyc5lzv7xu"}}))
	txBytes, err := fullConfig.TxEncoder()(b.GetTx())
	require.NoError(t, err)

	bare := codectestutil.CodecOptions{}.NewInterfaceRegistry()
	std.RegisterInterfaces(bare)
	decode := NewTxConfig(codec.NewProtoCodec(bare), DefaultSignModes).TxDecoder()

	// The decoder's error for a message type the registry lacks.
	_, err = decode(txBytes)
	require.Error(t, err)
	require.True(t, isUnknownTypeURL(err), err.Error())

	// The registry's error for a known type URL that is not an sdk.Msg.
	dog, err := codectypes.NewAnyWithValue(&testdata.Dog{Name: "rex"})
	require.NoError(t, err)
	var msg sdk.Msg
	err = full.UnpackAny(&codectypes.Any{TypeUrl: dog.TypeUrl, Value: dog.Value}, &msg) // as decoded, no cached value
	require.Error(t, err)
	require.True(t, isUnknownTypeURL(err), err.Error())

	// Garbage bytes are not an unknown type: the caller skips that tx.
	_, err = decode([]byte{0xff, 0x01, 0x02})
	require.Error(t, err)
	require.False(t, isUnknownTypeURL(err), err.Error())
}
