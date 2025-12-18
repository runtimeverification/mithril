package blockstream

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	b "github.com/Overclock-Validator/mithril/pkg/block"
	"github.com/Overclock-Validator/mithril/pkg/rpcclient"
	"github.com/gagliardetto/solana-go/rpc"
	"github.com/panjf2000/ants/v2"
)

// === STRUCT ANALYSIS ===
// Complexity Score: 6
// Risk Level: Medium
//
// Summary: Consumer for fetching blocks from Solana blockchain via RPC or file system
//
// Preconditions:
// - rpcClient must be valid and connected
// - startSlot should be <= endSlot
// - streamChan should be unbuffered or have appropriate capacity
// - blockDir should exist if specified
//
// Postconditions:
// - Provides sequential block consumption from startSlot to endSlot
// - Supports both RPC and file-based block sources
// - Handles skipped slots gracefully
//
// State Changes:
// - currentSlot advances as blocks are consumed
// - streamChan receives parsed blocks
// === END ANALYSIS ===
type BlockConsumer struct {
	rpcClient         *rpcclient.RpcClient
	streamChan        chan *b.Block
	startSlot         uint64
	endSlot           uint64
	currentSlot       uint64
	totalSlotsToFetch uint64
	numInitialSlots   uint64
	// A directory containing files named SLOT.json that have
	// JSON marshaled *rpc.BlockResult in them. If nonempty,
	// will check for blocks here before using RPC.
	blockDir string
	useRpc   bool
}

type blockConsumerTaskInfo struct {
	slot uint64
	idx  uint64
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 3
// Risk Level: Low
//
// Summary: Constructor for BlockConsumer with configuration validation and setup
//
// Preconditions:
// - rpcClient must be valid and connected
// - startSlot should be <= endSlot
// - streamChan should have appropriate capacity
// - blockDir should be empty string or valid directory path
//
// Postconditions:
// - Returns configured BlockConsumer ready for block streaming
// - Calculates initial slots as minimum of requested and available range
// - Sets useRpc flag based on blockDir availability
//
// State Changes:
// - No state changes (constructor)
// === END ANALYSIS ===
func NewBlockConsumer(rpcClient *rpcclient.RpcClient, streamChan chan *b.Block, startSlot, endSlot uint64, numInitialSlots uint64, blockDir string) *BlockConsumer {
	return &BlockConsumer{
		rpcClient:         rpcClient,
		streamChan:        streamChan,
		totalSlotsToFetch: endSlot - startSlot,
		currentSlot:       startSlot,
		startSlot:         startSlot,
		endSlot:           endSlot,
		numInitialSlots:   min(numInitialSlots, endSlot-startSlot),
		blockDir:          blockDir,
		useRpc:            blockDir == "",
	}
}

// === METHOD ANALYSIS ===
// Complexity Score: 4
// Risk Level: Medium
//
// Summary: Attempts to load block data from local file system before RPC fallback
//
// Preconditions:
// - blockDir must be specified and point to valid directory
// - File named "{slot}.json" should exist in blockDir
// - File must contain valid JSON-encoded rpc.GetBlockResult
//
// Postconditions:
// - Returns parsed GetBlockResult if file exists and is valid
// - Returns error if blockDir empty, file not found, or decode fails
// - Used as first attempt before RPC fallback
//
// State Changes:
// - No state changes (read-only file operation)
// === END ANALYSIS ===
func (blockConsumer *BlockConsumer) tryGetBlockResultFromFile(slot uint64) (*rpc.GetBlockResult, error) {
	if blockConsumer.blockDir == "" {
		return nil, fmt.Errorf("no block directory specified")
	}
	blockFilename := filepath.Join(filepath.Clean(blockConsumer.blockDir), fmt.Sprintf("%d.json", slot))
	file, err := os.Open(blockFilename)
	if err != nil {
		return nil, fmt.Errorf("error opening blockFilename=%s: %w", blockFilename, err)
	}
	defer file.Close()

	// Create a decoder
	decoder := json.NewDecoder(file)

	out := &rpc.GetBlockResult{}
	// Decode JSON into target
	err = decoder.Decode(out)
	if err != nil {
		return nil, fmt.Errorf("decode error: %w", err)
	}

	return out, nil
}

// === METHOD ANALYSIS ===
// Complexity Score: 7
// Risk Level: High
// Status: Verified
//
// Summary: Fetches and parses block from file system or RPC with retry logic and error handling
//
// Preconditions:
// - slot must be valid slot number
// - RPC client must be connected if fallback needed
// - Block must be available (not in future)
//
// Postconditions:
// - Returns parsed Block object if successful
// - Returns nil for skipped slots (no error)
// - Panics on unrecoverable RPC errors
// - Handles temporary unavailability with retry loop
//
// State Changes:
// - No state changes (read-only operation with potential panic)
// === END ANALYSIS ===
func (blockConsumer *BlockConsumer) fetchAndParseBlock(slot uint64) *b.Block {
	var blockResult *rpc.GetBlockResult
	var err error

	if blockConsumer.useRpc {
		blockResult, err = blockConsumer.rpcClient.GetBlockConfirmed(uint64(slot))
		if err == rpcclient.SlotSkipped {
			return nil
		} else if err != nil {
			panic(fmt.Sprintf("error fetching block: %s\n", err))
		}
	} else {
		blockResult, err = blockConsumer.tryGetBlockResultFromFile(slot)
		if err != nil {
			for {
				blockResult, err = blockConsumer.rpcClient.GetBlockConfirmed(uint64(slot))
				if err == nil {
					break
				} else if err == rpcclient.SlotSkipped {
					return nil
				} else if strings.Contains(err.Error(), "Block not available for slot") { // we're too early. wait for a bit.
					time.Sleep(500 * time.Millisecond)
				} else {
					panic(fmt.Sprintf("error fetching block: %s\n", err))
				}
			}
		}
	}

	// skipped slot
	if blockResult.BlockTime == nil {
		return nil
	}

	block, err := b.FromBlockResult(blockResult, slot, blockConsumer.rpcClient)
	if err != nil {
		panic(fmt.Sprintf("error creating block from BlockResult: %s\n", err))
	}

	block.Slot = slot
	return block
}

// === METHOD ANALYSIS ===
// Complexity Score: 6
// Risk Level: Medium
// Status: Verified
//
// Summary: Downloads initial batch of blocks concurrently using worker pool for performance
//
// Preconditions:
// - numInitialSlots must be <= remaining slots to fetch
// - Worker pool must be available
// - streamChan must be ready to receive blocks
//
// Postconditions:
// - Fetches numInitialSlots blocks concurrently with 10 worker threads
// - Blocks sent to streamChan in sequential order
// - currentSlot advanced by numInitialSlots
// - Skipped slots filtered out before sending
//
// State Changes:
// - Advances currentSlot by numInitialSlots
// - Sends blocks to streamChan
// === END ANALYSIS ===
func (blockConsumer *BlockConsumer) DownloadInitialBlocks() {
	blocks := make([]*b.Block, blockConsumer.numInitialSlots)
	var wg sync.WaitGroup

	workerPool, _ := ants.NewPoolWithFunc(10, func(i interface{}) {
		defer wg.Done()
		taskInfo := i.(blockConsumerTaskInfo)
		slot := taskInfo.slot
		idx := taskInfo.idx

		block := blockConsumer.fetchAndParseBlock(slot)
		blocks[idx] = block
	})

	var idx uint64
	for ; blockConsumer.currentSlot < blockConsumer.startSlot+blockConsumer.numInitialSlots; blockConsumer.currentSlot++ {
		ti := blockConsumerTaskInfo{slot: blockConsumer.currentSlot, idx: idx}
		wg.Add(1)
		workerPool.Invoke(ti)
		idx++
	}
	wg.Wait()

	for i := uint64(0); i < blockConsumer.numInitialSlots; i++ {
		if blocks[i] != nil {
			blockConsumer.streamChan <- blocks[i]
		}
	}
}

// === METHOD ANALYSIS ===
// Complexity Score: 4
// Risk Level: Medium
// Status: Verified
//
// Summary: Streams remaining blocks sequentially from current slot to end slot
//
// Preconditions:
// - currentSlot should be set to next slot to fetch
// - endSlot should be greater than currentSlot
// - streamChan should be ready to receive blocks
//
// Postconditions:
// - Fetches all remaining blocks from currentSlot to endSlot
// - Blocks sent to streamChan as they are fetched
// - Channel closed after all blocks processed
// - Skipped slots filtered out before sending
//
// State Changes:
// - Advances currentSlot to endSlot
// - Sends blocks to streamChan
// - Closes streamChan when complete
// === END ANALYSIS ===
func (blockConsumer *BlockConsumer) StartAsyncBlockStream() {
	for ; blockConsumer.currentSlot < blockConsumer.endSlot; blockConsumer.currentSlot++ {
		newBlock := blockConsumer.fetchAndParseBlock(blockConsumer.currentSlot)
		if newBlock != nil {
			blockConsumer.streamChan <- newBlock
		}
	}
	close(blockConsumer.streamChan)
}
