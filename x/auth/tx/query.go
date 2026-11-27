package tx

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	coretypes "github.com/cometbft/cometbft/rpc/core/types"

	"github.com/cosmos/cosmos-sdk/client"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	querytypes "github.com/cosmos/cosmos-sdk/types/query"
)

// QueryTxsByEvents retrieves a list of paginated transactions from CometBFT's
// TxSearch RPC method given a set of pagination criteria and an events query.
// Note, the events query must be valid based on CometBFT's query semantics.
// An error is returned if the query or parsing fails or if the query is empty.
//
// Note, if an empty orderBy is provided, the default behavior is ascending. If
// negative values are provided for page or limit, defaults will be used.
func QueryTxsByEvents(clientCtx client.Context, page, limit int, query, orderBy string) (*sdk.SearchTxsResult, error) {
	return QueryTxsByEventsWithContext(clientCtx.GetCmdContextWithFallback(), clientCtx, page, limit, query, orderBy)
}

// QueryTxsByEventsWithContext is QueryTxsByEvents bound to ctx: the search and
// the block time lookups stop when ctx is done.
func QueryTxsByEventsWithContext(ctx context.Context, clientCtx client.Context, page, limit int, query, orderBy string) (*sdk.SearchTxsResult, error) {
	if len(query) == 0 {
		return nil, errors.New("query cannot be empty")
	}

	// CometBFT node.TxSearch that is used for querying txs defines pages
	// starting from 1, so we default to 1 if not provided in the request.
	if page <= 0 {
		page = 1
	}

	if limit <= 0 {
		limit = querytypes.DefaultLimit
	}

	node, err := clientCtx.GetNode()
	if err != nil {
		return nil, err
	}

	resTxs, err := node.TxSearch(ctx, query, false, &page, &limit, orderBy)
	if err != nil {
		return nil, fmt.Errorf("failed to search for txs: %w", err)
	}

	blockTimes, err := getBlockTimesForTxResults(ctx, node, resTxs.Txs)
	if err != nil {
		return nil, err
	}

	txs, err := formatTxResults(clientCtx.TxConfig, resTxs.Txs, blockTimes)
	if err != nil {
		return nil, err
	}

	return sdk.NewSearchTxsResult(uint64(resTxs.TotalCount), uint64(len(txs)), uint64(page), uint64(limit), txs), nil
}

// QueryTx queries for a single transaction by a hash string in hex format. An
// error is returned if the transaction does not exist or cannot be queried.
func QueryTx(clientCtx client.Context, hashHexStr string) (*sdk.TxResponse, error) {
	return QueryTxWithContext(clientCtx.GetCmdContextWithFallback(), clientCtx, hashHexStr)
}

// QueryTxWithContext is QueryTx bound to ctx.
func QueryTxWithContext(ctx context.Context, clientCtx client.Context, hashHexStr string) (*sdk.TxResponse, error) {
	hash, err := hex.DecodeString(hashHexStr)
	if err != nil {
		return nil, err
	}

	node, err := clientCtx.GetNode()
	if err != nil {
		return nil, err
	}

	// The response carries no proof, and prove=true makes CometBFT load the
	// whole block (https://github.com/cosmos/cosmos-sdk/issues/6807).
	resTx, err := node.Tx(ctx, hash, false)
	if err != nil {
		return nil, err
	}

	blockTimes, err := getBlockTimesForTxResults(ctx, node, []*coretypes.ResultTx{resTx})
	if err != nil {
		return nil, err
	}

	out, err := mkTxResult(clientCtx.TxConfig, resTx, blockTimes[resTx.Height])
	if err != nil {
		return out, err
	}

	return out, nil
}

// formatTxResults parses the indexed txs into a slice of TxResponse objects.
func formatTxResults(txConfig client.TxConfig, resTxs []*coretypes.ResultTx, blockTimes map[int64]string) ([]*sdk.TxResponse, error) {
	var err error
	out := make([]*sdk.TxResponse, len(resTxs))
	for i := range resTxs {
		out[i], err = mkTxResult(txConfig, resTxs[i], blockTimes[resTxs[i].Height])
		if err != nil {
			return nil, err
		}
	}

	return out, nil
}

// headerClient is implemented by the CometBFT local and HTTP clients. A header
// carries the block time without loading the block's transactions.
type headerClient interface {
	Header(ctx context.Context, height *int64) (*coretypes.ResultHeader, error)
}

// getBlockTimesForTxResults returns the RFC 3339 block time for every height in
// resTxs, reading headers rather than full blocks when the node supports it.
func getBlockTimesForTxResults(ctx context.Context, node client.CometRPC, resTxs []*coretypes.ResultTx) (map[int64]string, error) {
	blockTimes := make(map[int64]string)
	for _, resTx := range resTxs {
		if _, ok := blockTimes[resTx.Height]; ok {
			continue
		}
		t, err := blockTime(ctx, node, resTx.Height)
		if err != nil {
			return nil, err
		}
		blockTimes[resTx.Height] = t.Format(time.RFC3339)
	}

	return blockTimes, nil
}

func blockTime(ctx context.Context, node client.CometRPC, height int64) (time.Time, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	if hc, ok := node.(headerClient); ok {
		res, err := hc.Header(ctx, &height)
		if err != nil {
			return time.Time{}, err
		}
		if res == nil || res.Header == nil {
			return time.Time{}, fmt.Errorf("block header at height %d is not available", height)
		}
		return res.Header.Time, nil
	}

	res, err := node.Block(ctx, &height)
	if err != nil {
		return time.Time{}, err
	}
	if res == nil || res.Block == nil {
		return time.Time{}, fmt.Errorf("block at height %d is not available", height)
	}
	return res.Block.Time, nil
}

func mkTxResult(txConfig client.TxConfig, resTx *coretypes.ResultTx, blockTime string) (*sdk.TxResponse, error) {
	txb, err := txConfig.TxDecoder()(resTx.Tx)
	if err != nil {
		return nil, err
	}
	p, ok := txb.(intoAny)
	if !ok {
		return nil, fmt.Errorf("expecting a type implementing intoAny, got: %T", txb)
	}
	any := p.AsAny()
	return sdk.NewResponseResultTx(resTx, any, blockTime), nil
}

// Deprecated: this interface is used only internally for scenario we are
// deprecating (StdTxConfig support)
type intoAny interface {
	AsAny() *codectypes.Any
}
