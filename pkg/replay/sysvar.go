package replay

import (
	"fmt"

	"github.com/Overclock-Validator/mithril/pkg/accounts"
	"github.com/Overclock-Validator/mithril/pkg/block"
	"github.com/Overclock-Validator/mithril/pkg/sealevel"
	"github.com/gagliardetto/solana-go"
)

const nsInSeconds = 1000000000

const maxAllowableDriftFast = 25
const maxAllowableDriftSlow = 150

type lastTimestampData struct {
	Timestamp int64
	Stake     uint64
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 6
// Risk Level: High
//
// Summary: Updates clock sysvar with current block timing and epoch information
//
// Preconditions:
// - clock must be valid SysvarClock pointer
// - block must contain valid timing and epoch data
// - SysvarCache.EpochSchedule must be properly initialized
//
// Postconditions:
// - Updates clock with block's unix timestamp and slot number
// - Updates epoch information and handles epoch transitions
// - Sets epoch start timestamp and leader schedule epoch on epoch change
// - Critical for blockchain timing consistency and epoch management
//
// State Changes:
// - Modifies clock UnixTimestamp, Slot, and Epoch fields
// - Updates EpochStartTimestamp and LeaderScheduleEpoch on epoch boundaries
// === END ANALYSIS ===
func updateClockSysvar(clock *sealevel.SysvarClock, block *block.Block) error {
	epochSchedule := sealevel.SysvarCache.EpochSchedule.Sysvar

	clock.UnixTimestamp = block.UnixTimestamp
	clock.Slot = block.Slot

	epochOld := clock.Epoch
	epochNew := block.Epoch
	clock.Epoch = epochNew

	if epochOld != epochNew {
		clock.EpochStartTimestamp = clock.UnixTimestamp
		clock.LeaderScheduleEpoch = epochSchedule.LeaderScheduleEpoch(clock.Slot)
	}

	return nil
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 5
// Risk Level: Medium
//
// Summary: Collects and updates system variable accounts for account data hashing (ADH)
//
// Preconditions:
// - slotCtx must provide valid access to sysvar accounts
// - All required sysvar accounts must exist (clock, recent block hashes, slot hashes, slot history)
//
// Postconditions:
// - Returns array of updated sysvar accounts for hashing
// - Updates slot history sysvar with current slot information
// - Critical for account data hash computation in consensus validation
//
// State Changes:
// - May modify slot history sysvar account data
// === END ANALYSIS ===
func collectAndUpdateSysvarAcctsForAdh(slotCtx *sealevel.SlotCtx) []*accounts.Account {
	sysvarPubkeys := []solana.PublicKey{sealevel.SysvarClockAddr, sealevel.SysvarRecentBlockHashesAddr, sealevel.SysvarSlotHashesAddr, sealevel.SysvarSlotHistoryAddr}
	var sysvarAccts []*accounts.Account

	for _, pk := range sysvarPubkeys {
		acct, err := slotCtx.GetAccount(pk)
		if err != nil {
			panic(fmt.Sprintf("unable to get sysvar account for ADH: %s", pk))
		}

		if acct.Key == sealevel.SysvarSlotHistoryAddr {
			slotHistory := sealevel.SysvarCache.SlotHistory.Sysvar
			slotHistory.Add(slotCtx.Slot)
			slotHistory.SetNextSlot(slotCtx.Slot + 1)
			newSlotHistoryBytes := slotHistory.MustMarshal()
			copy(acct.Data, newSlotHistoryBytes)
		}
		sysvarAccts = append(sysvarAccts, acct)
	}
	return sysvarAccts
}
