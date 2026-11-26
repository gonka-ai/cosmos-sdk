package tx

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	errorsmod "cosmossdk.io/errors"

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
