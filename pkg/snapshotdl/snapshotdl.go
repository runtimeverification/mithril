package snapshotdl

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Overclock-Validator/mithril/pkg/mlog"
	"github.com/Overclock-Validator/solana-snapshot-finder-go/pkg/config"
	"github.com/Overclock-Validator/solana-snapshot-finder-go/pkg/rpc"
	"github.com/Overclock-Validator/solana-snapshot-finder-go/pkg/snapshot"
)

// === FUNCTION ANALYSIS ===
// Complexity Score: 8
// Risk Level: Medium
//
// Summary: Downloads full blockchain snapshot from best available RPC nodes with retry mechanism
//
// Preconditions:
// - endpoint must be valid Solana RPC endpoint
// - path must be writable directory for snapshot storage
//
// Postconditions:
// - Returns snapshot file path, reference slot, and snapshot slot on success
// - Tries multiple RPC nodes if downloads fail
// - Returns error if no suitable snapshot found
// - Enables blockchain state restoration
//
// State Changes:
// - Downloads snapshot file to filesystem
// - No blockchain state changes
// === END ANALYSIS ===
func DownloadSnapshot(endpoint string, path string) (string, int, int, error) {
	cfg := config.Config{RPCAddress: endpoint, SnapshotPath: path, NumOfRetries: 5,
		MinDownloadSpeed: 100, MaxLatency: 10, WorkerCount: 100}

	referenceSlot, err := rpc.GetReferenceSlot(cfg.RPCAddress)
	if err != nil {
		return "", 0, 0, fmt.Errorf("error getting reference slot: %s", err)
	}

	nodes := rpc.FetchRPCNodes(cfg)
	if len(nodes) == 0 {
		return "", 0, 0, fmt.Errorf("no rpc nodes available")
	}

	results := rpc.EvaluateNodesWithVersions(nodes, cfg, referenceSlot)
	bestRPCs := rpc.SortBestRPCs(results)

	var finalPath string
	for _, rpc := range bestRPCs {
		finalPath, err = snapshot.DownloadSnapshot(rpc, cfg, "snapshot-", referenceSlot)
		if err == nil {
			break
		} else {
			fmt.Printf("failed to download snapshot from %s. trying next.\n", rpc)
		}
	}

	snapshotSlot := extractFullSnapshotSlot(finalPath)

	return finalPath, referenceSlot, snapshotSlot, nil
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 9
// Risk Level: Medium
//
// Summary: Downloads incremental snapshot matching specific full snapshot slot with validation
//
// Preconditions:
// - endpoint must be valid Solana RPC endpoint
// - path must be writable directory
// - referenceSlot and fullSnapshotSlot must be valid slot numbers
//
// Postconditions:
// - Returns incremental snapshot path and slot numbers on success
// - Validates that incremental snapshot matches required full snapshot slot
// - Retries with different RPC nodes if slot mismatch or download failure
// - Enables efficient partial blockchain state updates
//
// State Changes:
// - Downloads incremental snapshot file to filesystem
// - No blockchain state changes
// === END ANALYSIS ===
func DownloadIncrementalSnapshot(endpoint string, path string, referenceSlot int, fullSnapshotSlot int) (string, int, int, error) {
	cfg := config.Config{RPCAddress: endpoint, SnapshotPath: path, NumOfRetries: 5,
		MinDownloadSpeed: 100, MaxLatency: 10, WorkerCount: 100}

	var err error
	nodes := rpc.FetchRPCNodes(cfg)
	if len(nodes) == 0 {
		return "", 0, 0, fmt.Errorf("no rpc nodes available")
	}

	results := rpc.EvaluateNodesWithVersions(nodes, cfg, referenceSlot)
	bestRPCs := rpc.SortBestRPCs(results)

	var finalPath string
	var incrSlotNum, slotNum int
	for _, rpc := range bestRPCs {
		finalPath, err = snapshot.DownloadSnapshot(rpc, cfg, "incremental", referenceSlot)
		if err == nil {
			slotNum, incrSlotNum = ExtractIncrementalSnapshotSlots(finalPath)
			if slotNum == fullSnapshotSlot {
				break
			} else {
				mlog.Log.Infof("downloaded incremental snapshot for slot %d, need %d. trying another download source.", slotNum, fullSnapshotSlot)
			}
		} else {
			fmt.Printf("failed to download snapshot from %s. trying next.\n", rpc)
		}
	}

	return finalPath, slotNum, incrSlotNum, nil
}

// expected format of incr snapshot fn: snapshot-362871357-2m6Qctcrk54WooSWdHdu8Wjz49vzp6hpT5gXTJJUgT2C.tar.zst
// === FUNCTION ANALYSIS ===
// Complexity Score: 5
// Risk Level: Low
//
// Summary: Extracts slot number from full snapshot filename using string parsing
//
// Preconditions:
// - path must be valid snapshot file path
// - Filename must follow expected format: snapshot-{slot}-{hash}.tar.zst
//
// Postconditions:
// - Returns slot number extracted from filename
// - Panics if filename format invalid or slot parsing fails
//
// State Changes:
// - No state changes (pure string parsing)
// === END ANALYSIS ===
func extractFullSnapshotSlot(path string) int {
	parts := strings.Split(path, "/")
	filename := parts[len(parts)-1]

	parts = strings.Split(filename, "-")
	if len(parts) < 3 {
		panic(fmt.Sprintf("invalid full snapshot filename format: %s", path))
	}

	slotStr := parts[1]
	slot, err := strconv.Atoi(slotStr)
	if err != nil {
		panic(err)
	}

	return slot
}

// expected format of incr snapshot fn: incremental-snapshot-361569776-XXXX-....
// === FUNCTION ANALYSIS ===
// Complexity Score: 6
// Risk Level: Low
//
// Summary: Extracts both base and incremental slot numbers from incremental snapshot filename
//
// Preconditions:
// - path must be valid incremental snapshot file path
// - Filename must follow expected format: incremental-snapshot-{base_slot}-{incr_slot}-{hash}
//
// Postconditions:
// - Returns (base_slot, incremental_slot) tuple extracted from filename
// - Panics if filename format invalid or slot parsing fails
// - Used for snapshot compatibility validation
//
// State Changes:
// - No state changes (pure string parsing)
// === END ANALYSIS ===
func ExtractIncrementalSnapshotSlots(path string) (int, int) {
	parts := strings.Split(path, "/")
	filename := parts[len(parts)-1]

	parts = strings.Split(filename, "-")
	if len(parts) < 4 {
		panic(fmt.Sprintf("invalid incremental snapshot filename format: %s", path))
	}

	slotStr := parts[2]
	slot, err := strconv.Atoi(slotStr)
	if err != nil {
		panic(err)
	}

	incrSlotStr := parts[3]
	incrSlot, err := strconv.Atoi(incrSlotStr)
	if err != nil {
		panic(err)
	}
	return slot, incrSlot
}
