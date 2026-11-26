package tx

import (
	"context"
	"fmt"
	"strings"

	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	errorsmod "cosmossdk.io/errors"

	"github.com/cosmos/cosmos-sdk/client"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
)

// BaseApp does not serve GetTxsEvent and GetBlockWithTxs as ABCI queries. A
// client.Context without a gRPC client (the REST gateway of a node with gRPC
// disabled, CLI and Go clients pointed at a CometBFT RPC endpoint) sent them as
// ABCI queries; it now runs them itself through its CometBFT client, the same
// calls the application made for it. Results, the x-cosmos-block-height
// header and the gRPC code of errors match the former ABCI route.
//
// The client now decodes the txs with its own TxConfig: it needs one, and
// its interface registry must know the app's message types (before, it
// needed them to unpack the response).
func init() {
	client.RegisterClientSideQuery("/cosmos.tx.v1beta1.Service/GetTxsEvent",
		func(ctx context.Context, clientCtx client.Context, req, reply any) (_ int64, err error) {
			defer recoverAsABCIPanic(&err)
			in, ok := req.(*txtypes.GetTxsEventRequest)
			out, ok2 := reply.(*txtypes.GetTxsEventResponse)
			if !ok || !ok2 {
				return 0, fmt.Errorf("unexpected types %T, %T", req, reply)
			}
			if err := requireTxConfig(clientCtx, "GetTxsEvent"); err != nil {
				return 0, err
			}
			height, err := clientQueryHeight(ctx, clientCtx)
			if err != nil {
				return 0, err
			}
			res, err := clientTxServer(clientCtx).GetTxsEvent(ctx, in)
			if err != nil {
				return 0, abciQueryError(err)
			}
			*out = *res
			return height, nil
		})

	client.RegisterClientSideQuery("/cosmos.tx.v1beta1.Service/GetBlockWithTxs",
		func(ctx context.Context, clientCtx client.Context, req, reply any) (_ int64, err error) {
			defer recoverAsABCIPanic(&err)
			in, ok := req.(*txtypes.GetBlockWithTxsRequest)
			out, ok2 := reply.(*txtypes.GetBlockWithTxsResponse)
			if !ok || !ok2 {
				return 0, fmt.Errorf("unexpected types %T, %T", req, reply)
			}
			if err := requireTxConfig(clientCtx, "GetBlockWithTxs"); err != nil {
				return 0, err
			}
			height, err := clientQueryHeight(ctx, clientCtx)
			if err != nil {
				return 0, err
			}
			// Like the node, skip txs that cannot be decoded at all (a
			// proposer may include garbage bytes). A tx whose message type
			// this client's registry lacks is an error instead: the node
			// decoded it, and unpacking the ABCI response failed on it.
			var unknownType error
			res, err := clientTxServer(clientCtx).getBlockWithTxs(ctx, in, height, func(err error) {
				if unknownType == nil && isUnknownTypeURL(err) {
					unknownType = err
				}
			})
			if err != nil {
				return 0, abciQueryError(err)
			}
			if unknownType != nil {
				return 0, fmt.Errorf("decoding a tx of block %d: %s", in.Height, unknownType.Error())
			}
			*out = *res
			return height, nil
		})
}

func clientTxServer(clientCtx client.Context) txServer {
	return txServer{clientCtx: clientCtx, interfaceRegistry: clientCtx.InterfaceRegistry}
}

// clientQueryHeight is the height the ABCI route ran the query at:
// clientCtx.Height (set from the x-cosmos-block-height header), else the
// application's last committed height. BaseApp refused a height above that,
// and a node before its first block, before running the handler; the client
// mapped those SDK errors to codes.Unknown.
func clientQueryHeight(ctx context.Context, clientCtx client.Context) (int64, error) {
	node, err := clientCtx.GetNode()
	if err != nil {
		return 0, err
	}
	info, err := node.ABCIInfo(ctx)
	if err != nil {
		return 0, err
	}
	last := info.Response.LastBlockHeight
	if last == 0 {
		return 0, grpcstatus.Error(codes.Unknown, errorsmod.Wrapf(sdkerrors.ErrInvalidHeight,
			"%s is not ready; please wait for first block", info.Response.Data).Error())
	}
	if clientCtx.Height == 0 {
		return last, nil
	}
	if clientCtx.Height > last {
		return 0, grpcstatus.Error(codes.Unknown, errorsmod.Wrap(sdkerrors.ErrInvalidHeight,
			"cannot query with height in the future; please provide a valid height").Error())
	}
	return clientCtx.Height, nil
}

// isUnknownTypeURL reports whether a tx decode error comes from a type URL
// the interface registry cannot resolve. The decoder wraps the registry's
// error as text, so only its message is left to match.
func isUnknownTypeURL(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "resolve type URL") || strings.Contains(msg, "no concrete type registered for type URL")
}

func requireTxConfig(clientCtx client.Context, method string) error {
	if clientCtx.TxConfig == nil {
		return grpcstatus.Errorf(codes.FailedPrecondition,
			"%s without a gRPC client needs client.Context.TxConfig to decode txs", method)
	}
	return nil
}

// recoverAsABCIPanic turns a panic in a client-side query into the error the
// ABCI route returned for it: BaseApp.Query recovered it as ErrPanic.
func recoverAsABCIPanic(err *error) {
	if r := recover(); r != nil {
		*err = abciResultError(errorsmod.Wrapf(sdkerrors.ErrPanic, "%v", r))
	}
}

// abciQueryError turns a service error into the error the client saw when the
// call went through ABCI: BaseApp converted it to an SDK error and the client
// mapped the ABCI code back to a gRPC code.
func abciQueryError(err error) error {
	return abciResultError(grpcToSDKError(err))
}

// abciResultError is the error the client saw for an ABCI query result
// carrying the SDK error sdkErr.
func abciResultError(sdkErr error) error {
	_, code, log := errorsmod.ABCIInfo(sdkErr, false)
	switch code {
	case sdkerrors.ErrInvalidRequest.ABCICode():
		return grpcstatus.Error(codes.InvalidArgument, log)
	case sdkerrors.ErrUnauthorized.ABCICode():
		return grpcstatus.Error(codes.Unauthenticated, log)
	case sdkerrors.ErrKeyNotFound.ABCICode():
		return grpcstatus.Error(codes.NotFound, log)
	default:
		return grpcstatus.Error(codes.Unknown, log)
	}
}

// grpcToSDKError is BaseApp's conversion of a gRPC handler error
// (baseapp.gRPCErrorToSDKError).
func grpcToSDKError(err error) error {
	status, ok := grpcstatus.FromError(err)
	if !ok {
		return errorsmod.Wrap(sdkerrors.ErrInvalidRequest, err.Error())
	}
	switch status.Code() {
	case codes.NotFound:
		return errorsmod.Wrap(sdkerrors.ErrKeyNotFound, err.Error())
	case codes.InvalidArgument, codes.FailedPrecondition:
		return errorsmod.Wrap(sdkerrors.ErrInvalidRequest, err.Error())
	case codes.Unauthenticated:
		return errorsmod.Wrap(sdkerrors.ErrUnauthorized, err.Error())
	default:
		return errorsmod.Wrap(sdkerrors.ErrUnknownRequest, err.Error())
	}
}
