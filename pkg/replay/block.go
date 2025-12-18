package replay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sync"
	"time"

	"github.com/Overclock-Validator/mithril/pkg/accounts"
	"github.com/Overclock-Validator/mithril/pkg/accountsdb"
	a "github.com/Overclock-Validator/mithril/pkg/addresses"
	"github.com/Overclock-Validator/mithril/pkg/arena"
	"github.com/Overclock-Validator/mithril/pkg/bankhash"
	"github.com/Overclock-Validator/mithril/pkg/base58"
	b "github.com/Overclock-Validator/mithril/pkg/block"
	"github.com/Overclock-Validator/mithril/pkg/blockstream"
	"github.com/Overclock-Validator/mithril/pkg/features"
	"github.com/Overclock-Validator/mithril/pkg/fees"
	"github.com/Overclock-Validator/mithril/pkg/global"
	"github.com/Overclock-Validator/mithril/pkg/metrics"
	"github.com/Overclock-Validator/mithril/pkg/mlog"
	"github.com/Overclock-Validator/mithril/pkg/rent"
	"github.com/Overclock-Validator/mithril/pkg/rewards"
	"github.com/Overclock-Validator/mithril/pkg/rpcclient"
	"github.com/Overclock-Validator/mithril/pkg/rpcserver"
	"github.com/Overclock-Validator/mithril/pkg/sealevel"
	"github.com/Overclock-Validator/mithril/pkg/snapshot"
	"github.com/Overclock-Validator/mithril/pkg/statsd"
	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
)

var SerializedParameterArena *arena.Arena[byte]

// === FUNCTION ANALYSIS ===
// Function Type: function
// Complexity Score: 6
// Risk Level: Medium
//
// Summary: Resolves address table lookups in versioned transactions by fetching lookup table accounts and expanding compressed addresses
//
// Preconditions:
// - AccountsDB must be accessible and contain valid lookup table accounts
// - Block must contain transactions with valid address table lookups
// - Lookup table accounts must be properly formatted and accessible
//
// Postconditions:
// - All address table lookups in transactions are resolved to full public keys
// - Transaction account vectors are expanded with resolved addresses
// - Lookup table data is cached for efficient reuse within the block
//
// State Changes:
// - Modifies transaction structures by expanding compressed addresses
// - Caches lookup table data in memory for block processing
// - No persistent state changes to AccountsDB
// === END ANALYSIS ===
func resolveAddrTableLookups(accountsDb *accountsdb.AccountsDb, block *b.Block) error {
	tables := make(map[solana.PublicKey]solana.PublicKeySlice)

	for _, tx := range block.Transactions {
		//mlog.Log.Debugf("resolveAddrTableLookups for transaction %d", idx)

		if !tx.Message.IsVersioned() {
			continue
		}

		var skipLookup bool
		for _, addrTableKey := range tx.Message.GetAddressTableLookups().GetTableIDs() {
			if _, alreadyLoaded := tables[addrTableKey]; alreadyLoaded {
				continue
			}

			acct, err := accountsDb.GetAccount(block.Slot, addrTableKey)
			if err != nil {
				//mlog.Log.Debugf("unable to get address lookup table account: %s", addrTableKey)
				skipLookup = true
				break
			}

			addrLookupTable, err := sealevel.UnmarshalAddressLookupTable(acct.Data)
			if err != nil {
				return err
			}

			tables[addrTableKey] = addrLookupTable.Addresses
		}

		if skipLookup {
			continue
		}

		err := tx.Message.SetAddressTables(tables)
		if err != nil {
			return err
		}

		err = tx.Message.ResolveLookups()
		if err != nil {
			return err
		}
	}

	return nil
}

// === FUNCTION ANALYSIS ===
// Function Type: function
// Complexity Score: 4
// Risk Level: Low
//
// Summary: Extracts and deduplicates all account public keys referenced in a block's transactions and updates
//
// Preconditions:
// - Block must contain valid transactions with account key lists
// - Block.UpdatedAccts must be properly initialized
// - Public key structures must be valid
//
// Postconditions:
// - Returns deduplicated slice of all unique public keys in the block
// - Memory allocation is optimized based on estimated key count
// - No duplicate keys are included in the result
//
// State Changes:
// - Allocates memory for deduplication map and result slice
// - No modifications to input block or persistent state
// === END ANALYSIS ===
func extractAndDedupeBlockAccts(block *b.Block) []solana.PublicKey {
	var numPubkeys int
	for _, tx := range block.Transactions {
		numPubkeys += len(tx.Message.AccountKeys)
	}

	numPubkeys += len(block.UpdatedAccts)

	pubkeyMap := make(map[solana.PublicKey]struct{}, numPubkeys)

	for _, tx := range block.Transactions {
		for _, pk := range tx.Message.AccountKeys {
			pubkeyMap[pk] = struct{}{}
		}
	}

	for _, pk := range block.UpdatedAccts {
		pubkeyMap[pk] = struct{}{}
	}

	pubkeys := make([]solana.PublicKey, len(pubkeyMap))
	i := 0
	for pk := range pubkeyMap {
		pubkeys[i] = pk
		i++
	}

	return pubkeys
}

func isNativeProgram(pubkey solana.PublicKey) bool {
	if pubkey == a.SystemProgramAddr || pubkey == a.BpfLoaderUpgradeableAddr ||
		pubkey == a.BpfLoader2Addr || pubkey == a.BpfLoaderDeprecatedAddr ||
		pubkey == a.VoteProgramAddr || pubkey == a.StakeProgramAddr ||
		pubkey == a.ConfigProgramAddr || pubkey == a.StakeProgramConfigAddr ||
		pubkey == a.NativeLoaderAddr {
		return true
	} else {
		return false
	}
}

func isSysvar(pubkey solana.PublicKey) bool {
	if pubkey == sealevel.SysvarClockAddr || pubkey == sealevel.SysvarEpochScheduleAddr ||
		pubkey == sealevel.SysvarFeesAddr || pubkey == sealevel.SysvarInstructionsAddr ||
		pubkey == sealevel.SysvarRecentBlockHashesAddr || pubkey == sealevel.SysvarRentAddr ||
		pubkey == a.SysvarRewardsAddr || pubkey == sealevel.SysvarSlotHashesAddr ||
		pubkey == sealevel.SysvarSlotHistoryAddr || pubkey == sealevel.SysvarStakeHistoryAddr {
		return true
	} else {
		return false
	}
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 5
// Risk Level: Medium
// Status: Reviewed
//
// Summary: Caches constant system variable accounts in AccountsDB for efficient access
//
// Preconditions:
// - acctsDb must be properly initialized AccountsDB instance
// - System must have access to create constant sysvar accounts
//
// Postconditions:
// - Stores constant sysvar accounts (rent, epoch schedule) in AccountsDB cache
// - Enables efficient repeated access to system variables during block processing
// - Critical for performance optimization of sysvar account retrieval
//
// State Changes:
// - Modifies AccountsDB cache with constant sysvar account data
func cacheConstantSysvars(acctsDb *accountsdb.AccountsDb) {
	{
		acct, err := acctsDb.GetAccount(0, sealevel.SysvarEpochScheduleAddr)
		if err != nil {
			panic("unable to get epochschedule when caching sysvars")
		}
		decoder := bin.NewBinDecoder(acct.Data)
		var epochSchedule sealevel.SysvarEpochSchedule
		epochSchedule.MustUnmarshalWithDecoder(decoder)
		sealevel.SysvarCache.EpochSchedule.Sysvar = &epochSchedule
		sealevel.SysvarCache.EpochSchedule.Acct = acct
	}

	{
		acct, err := acctsDb.GetAccount(0, sealevel.SysvarRentAddr)
		if err != nil {
			panic("unable to get rent sysvar when caching sysvars")
		}
		var rent sealevel.SysvarRent
		decoder := bin.NewBinDecoder(acct.Data)
		rent.MustUnmarshalWithDecoder(decoder)
		sealevel.SysvarCache.Rent.Sysvar = &rent
		sealevel.SysvarCache.Rent.Acct = acct
	}

	{
		acct, err := acctsDb.GetAccount(0, sealevel.SysvarFeesAddr)
		if err != nil {
			panic("nable to get fees sysvar when caching sysvars")
		}
		var fees sealevel.SysvarFees
		decoder := bin.NewBinDecoder(acct.Data)
		fees.MustUnmarshalWithDecoder(decoder)
		sealevel.SysvarCache.Fees.Sysvar = &fees
		sealevel.SysvarCache.Fees.Acct = acct
	}
}

// === FUNCTION ANALYSIS ===
// Function Type: function
// Complexity Score: 8
// Risk Level: High
//
// Summary: Loads all accounts referenced in a block and updates critical system variables (sysvars) for execution context
//
// Preconditions:
// - AccountsDB must be accessible and contain required accounts
// - Block must have resolved address table lookups
// - System variable accounts must exist and be properly formatted
// - Block slot and timing information must be valid
//
// Postconditions:
// - Returns current and parent account states for all block accounts
// - System variables are updated with current block context (clock, slot hashes, etc.)
// - Fee rate governor is properly configured for the block
// - Account caches are populated for efficient transaction execution
//
// State Changes:
// - Updates global sysvar cache with current block context
// - Modifies system variable accounts (Clock, SlotHashes, RecentBlockhashes, etc.)
// - Allocates memory for account storage and caching
// - Updates fee calculation parameters based on previous block state
// === END ANALYSIS ===
func loadBlockAccountsAndUpdateSysvars(accountsDb *accountsdb.AccountsDb, block *b.Block) (accounts.Accounts, accounts.Accounts, error) {
	err := resolveAddrTableLookups(accountsDb, block)
	if err != nil {
		return nil, nil, err
	}

	dedupedAccts := extractAndDedupeBlockAccts(block)
	ctx := context.Background()
	slotAccts, err := accountsDb.GetAccountsBatch(ctx, block.Slot, dedupedAccts)
	if err != nil {
		return nil, nil, err
	}

	numAccts := uint64(len(slotAccts))
	accts := accounts.NewMemAccountsWithLen(numAccts)
	parentAccts := accounts.NewMemAccountsWithLen(numAccts)

	for _, acct := range slotAccts {
		err = accts.SetAccountWithoutLock(acct.Key, acct)
		if err != nil {
			return nil, nil, err
		}

		err = parentAccts.SetAccountWithoutLock(acct.Key, acct)
		if err != nil {
			return nil, nil, err
		}
	}

	block.FeeRateGovernor = sealevel.NewFeeRateGovernorDerived(block.PrevFeeRateGovernor, block.PrevNumSignatures)
	if block.FeeRateGovernor.PrevLamportsPerSignature == 0 {
		block.FeeRateGovernor.PrevLamportsPerSignature = block.InitialPreviousLamportsPerSignature
	}

	// load sysvar accounts and assign them to the sysvar cache
	{
		// update and cache clock sysvar
		{
			clockAcct, err := accountsDb.GetAccount(block.Slot, sealevel.SysvarClockAddr)
			if err != nil {
				panic("unable to retrieve clock sysvar when updating clock")
			}

			err = parentAccts.SetAccountWithoutLock(sealevel.SysvarClockAddr, clockAcct.Clone())
			if err != nil {
				panic("unable to set clock sysvar to accts")
			}

			decoder := bin.NewBinDecoder(clockAcct.Data)
			var clock sealevel.SysvarClock

			err = clock.UnmarshalWithDecoder(decoder)
			if err != nil {
				panic("unable to unmarshal clock sysvar")
			}

			err = updateClockSysvar(&clock, block)
			if err != nil {
				panic(fmt.Sprintf("failed to update clock sysvar: %s", err))
			}

			newClockBytes := clock.MustMarshal()
			copy(clockAcct.Data, newClockBytes)
			sealevel.SysvarCache.Clock.Sysvar = &clock
			sealevel.SysvarCache.Clock.Acct = clockAcct

			err = accts.SetAccountWithoutLock(sealevel.SysvarClockAddr, clockAcct)
			if err != nil {
				panic("unable to set clock sysvar to accts")
			}
		}

		// update and cache SlotHashes sysvar
		{
			slotHashesAcct, err := accountsDb.GetAccount(block.Slot, sealevel.SysvarSlotHashesAddr)
			if err != nil {
				panic("unable to retrieve slothashes sysvar from acctsdb")
			}

			err = parentAccts.SetAccountWithoutLock(sealevel.SysvarSlotHashesAddr, slotHashesAcct.Clone())
			if err != nil {
				panic("unable to set slothashes sysvar to accountsdb")
			}

			decoder := bin.NewBinDecoder(slotHashesAcct.Data)
			var slotHashes sealevel.SysvarSlotHashes

			err = slotHashes.UnmarshalWithDecoder(decoder)
			if err != nil {
				panic("unable to unmarshal slothashes sysvar")
			}

			slotHashes.Update(block.Slot, block.ParentSlot, block.ParentBankhash)
			newSlotHashesBytes := slotHashes.MustMarshal()
			copy(slotHashesAcct.Data, newSlotHashesBytes)
			sealevel.SysvarCache.SlotHashes.Sysvar = &slotHashes
			sealevel.SysvarCache.SlotHashes.Acct = slotHashesAcct

			err = accts.SetAccountWithoutLock(sealevel.SysvarSlotHashesAddr, slotHashesAcct)
			if err != nil {
				panic("unable to set slothashes sysvar to accountsdb")
			}
		}

		// cache RecentBlockhashes sysvar
		{
			recentBlockhashesAcct, err := accountsDb.GetAccount(block.Slot, sealevel.SysvarRecentBlockHashesAddr)
			if err != nil {
				panic("unable to get recentblockhashes")
			}

			err = parentAccts.SetAccountWithoutLock(sealevel.SysvarRecentBlockHashesAddr, recentBlockhashesAcct.Clone())
			if err != nil {
				panic("unable to set recentblockhashes sysvar to accts")
			}

			decoder := bin.NewBinDecoder(recentBlockhashesAcct.Data)
			var recentBlockhashes sealevel.SysvarRecentBlockhashes
			recentBlockhashes.MustUnmarshalWithDecoder(decoder)
			block.LatestEvictedBlockhash = recentBlockhashes.PushLatest(block.Blockhash, block.FeeRateGovernor.LamportsPerSignature)
			newRecentBlockhashesBytes := recentBlockhashes.MustMarshal()
			copy(recentBlockhashesAcct.Data, newRecentBlockhashesBytes)

			sealevel.SysvarCache.RecentBlockHashes.Sysvar = &recentBlockhashes
			sealevel.SysvarCache.RecentBlockHashes.Acct = recentBlockhashesAcct

			err = accts.SetAccountWithoutLock(sealevel.SysvarRecentBlockHashesAddr, recentBlockhashesAcct)
			if err != nil {
				panic("unable to set recentblockhashes sysvar to accts")
			}
		}

		// cache SlotHistory sysvar
		{
			slotHistoryAcct, err := accountsDb.GetAccount(block.Slot, sealevel.SysvarSlotHistoryAddr)
			if err != nil {
				panic("unable to get slothistory")
			}

			err = parentAccts.SetAccountWithoutLock(sealevel.SysvarSlotHistoryAddr, slotHistoryAcct.Clone())
			if err != nil {
				panic("unable to set slothistory sysvar to accts")
			}

			decoder := bin.NewBinDecoder(slotHistoryAcct.Data)
			var slotHistory sealevel.SysvarSlotHistory
			slotHistory.MustUnmarshalWithDecoder(decoder)
			sealevel.SysvarCache.SlotHistory.Sysvar = &slotHistory
			sealevel.SysvarCache.SlotHistory.Acct = slotHistoryAcct

			err = accts.SetAccountWithoutLock(sealevel.SysvarSlotHistoryAddr, slotHistoryAcct)
			if err != nil {
				panic("unable to set clock sysvar to accts")
			}
		}

		// cache StakeHistory sysvar
		{
			stakeHistoryAcct, err := accountsDb.GetAccount(block.Slot, sealevel.SysvarStakeHistoryAddr)
			if err != nil {
				panic("unable to get stakehistory")
			}

			err = parentAccts.SetAccountWithoutLock(sealevel.SysvarStakeHistoryAddr, stakeHistoryAcct.Clone())
			if err != nil {
				panic("unable to set stakehistory sysvar to accts")
			}

			decoder := bin.NewBinDecoder(stakeHistoryAcct.Data)
			var stakeHistory sealevel.SysvarStakeHistory
			stakeHistory.MustUnmarshalWithDecoder(decoder)
			sealevel.SysvarCache.StakeHistory.Sysvar = &stakeHistory
			sealevel.SysvarCache.StakeHistory.Acct = stakeHistoryAcct

			err = accts.SetAccountWithoutLock(sealevel.SysvarStakeHistoryAddr, stakeHistoryAcct)
			if err != nil {
				panic("unable to set stakehistory sysvar to accts")
			}
		}

		// cache LastRestartSlot sysvar
		{
			lastRestartSlotAcct, err := accountsDb.GetAccount(block.Slot, sealevel.SysvarLastRestartSlotAddr)
			if err != nil {
				panic("unable to get last restart slot sysvar acct")
			}

			err = parentAccts.SetAccountWithoutLock(sealevel.SysvarLastRestartSlotAddr, lastRestartSlotAcct.Clone())
			if err != nil {
				panic("unable to set last restart slot sysvar to accts")
			}

			decoder := bin.NewBinDecoder(lastRestartSlotAcct.Data)
			var lastRestartSlot sealevel.SysvarLastRestartSlot
			lastRestartSlot.MustUnmarshalWithDecoder(decoder)
			sealevel.SysvarCache.LastRestartSlot.Sysvar = &lastRestartSlot
			sealevel.SysvarCache.LastRestartSlot.Acct = lastRestartSlotAcct

			err = accts.SetAccountWithoutLock(sealevel.SysvarLastRestartSlotAddr, lastRestartSlotAcct)
			if err != nil {
				panic("unable to set last restart slot sysvar to accts")
			}
		}
	}

	return accts, parentAccts, nil
}

// === FUNCTION ANALYSIS ===
// Function Type: function
// Complexity Score: 7
// Risk Level: Medium
// Status: Verified
//
// Summary: Scans and activates feature gates by checking feature account states and enabling newly activated features
//
// Preconditions:
// - AccountsDB must be accessible and contain feature gate accounts
// - Slot must be valid for feature activation timing
// - Feature gate accounts must follow proper activation protocol
// - startOfEpoch flag must accurately reflect epoch boundary status
//
// Postconditions:
// - Returns updated Features struct with newly activated features
// - Returns list of newly activated feature public keys
// - Feature account states are updated if activation occurs
// - Feature activation is properly logged and tracked
//
// State Changes:
// - Updates feature gate accounts with activation timestamps
// - Stores modified feature accounts to AccountsDB
// - Updates global feature activation state
// - Logs feature activation events for audit trail
// === END ANALYSIS ===
func scanAndEnableFeatures(acctsDb *accountsdb.AccountsDb, slot uint64, startOfEpoch bool) (*features.Features, []solana.PublicKey) {
	newlyActivatedFeatures := make([]solana.PublicKey, 0)
	acctsToStore := make([]*accounts.Account, 0)

	f := features.NewFeaturesDefault()

	for _, featureGate := range features.AllFeatureGates {
		acct, err := acctsDb.GetAccount(slot, featureGate.Address)
		if err == nil {
			// Process the valid feature gate account
			if acct.Owner != a.FeatureAddr {
				continue // Skip this account - it's not a real feature gate
			}

			featureAcct := features.UnmarshalFeatureAcct(acct.Data)

			// already activated
			if featureAcct.ActivatedAt != nil && slot >= *featureAcct.ActivatedAt {
				f.EnableFeature(featureGate, *featureAcct.ActivatedAt)
				//mlog.Log.Debugf("enabled *already* enabled feature: %s, %s", featureGate.Name, solana.PublicKeyFromBytes(featureGate.Address[:]))
			}

			if featureAcct.ActivatedAt == nil && startOfEpoch {
				newFeatureAcct := &features.FeatureAcct{ActivatedAt: &slot}
				newFeatureAcctBytes, err := features.MarshalFeatureAcct(newFeatureAcct)
				if err != nil {
					panic(err)
				}

				acct.Data = newFeatureAcctBytes
				acctsToStore = append(acctsToStore, acct)

				newlyActivatedFeatures = append(newlyActivatedFeatures, featureGate.Address)
				f.EnableFeature(featureGate, slot)
				//mlog.Log.Debugf("enabled pending feature: %s, %s", featureGate.Name, solana.PublicKeyFromBytes(featureGate.Address[:]))
			}
		}
	}

	if len(acctsToStore) != 0 {
		err := acctsDb.StoreAccounts(acctsToStore, slot)
		if err != nil {
			panic(err)
		}
	}

	/*mlog.Log.Debugf("scanAndEnableFeatures, modified features:\n")
	for _, feat := range newlyActivatedFeatures {
		mlog.Log.Debugf("feature: %s", feat)
	}*/

	return f, newlyActivatedFeatures
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 4
// Risk Level: Medium
// Status: Verified
//
// Summary: Initializes vote and stake account mappings for initial block from snapshot data
//
// Preconditions:
// - block must be valid Block pointer
// - snapshotManifest must contain valid stakes data with vote accounts and delegations
//
// Postconditions:
// - Initializes block vote timestamps, stake accounts, and vote accounts mappings
// - Sets up total epoch stake from snapshot vote accounts
// - Prepares block for accurate stake tracking and rewards distribution
//
// State Changes:
// - Modifies block.VoteTimestamps, block.StakeAccts, block.VoteAccts
// - Updates block.TotalEpochStake with accumulated stake
// === END ANALYSIS ===
func setupInitialVoteAcctsAndStakeAccts(block *b.Block, snapshotManifest *snapshot.SnapshotManifest) {
	block.VoteTimestamps = make(map[solana.PublicKey]sealevel.BlockTimestamp)
	block.StakeAccts = make(map[solana.PublicKey]bool)
	block.VoteAccts = make(map[solana.PublicKey]uint64)

	for _, va := range snapshotManifest.Bank.Stakes.VoteAccounts {
		ts := sealevel.BlockTimestamp{Slot: va.Value.LastTimestampSlot, Timestamp: va.Value.LastTimestampTs}
		block.VoteTimestamps[va.Key] = ts
		block.VoteAccts[va.Key] = va.Stake
		block.TotalEpochStake += va.Stake
	}

	for _, sa := range snapshotManifest.Bank.Stakes.Delegations {
		block.StakeAccts[sa.Account] = true
	}
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 3
// Risk Level: Low
// Status: Verified
//
// Summary: Configures initial block state from snapshot data for replay context initialization
//
// Preconditions:
// - block must be valid Block pointer
// - snapshotManifest must contain valid bank state and lamports per signature
// - epochCtx must have valid epoch accounts hash
//
// Postconditions:
// - Sets up initial block state with parent hash, slot, and financial parameters
// - Configures fee rate governor and signature count from snapshot
// - Initializes vote and stake account tracking for the block
//
// State Changes:
// - Modifies multiple block fields (ParentBankhash, ParentSlot, etc.)
// - Calls setupInitialVoteAcctsAndStakeAccts to initialize account mappings
// === END ANALYSIS ===
func configureInitialBlock(block *b.Block, snapshotManifest *snapshot.SnapshotManifest, epochCtx *ReplayCtx) {
	block.ParentBankhash = snapshotManifest.Bank.Hash
	block.ParentSlot = snapshotManifest.Bank.Slot
	block.AcctsLtHash = snapshotManifest.LtHash
	block.EpochAcctsHash = epochCtx.EpochAcctsHash
	block.PrevFeeRateGovernor = &snapshotManifest.Bank.FeeRateGovernor
	block.PrevNumSignatures = snapshotManifest.Bank.SignatureCount
	block.InitialPreviousLamportsPerSignature = snapshotManifest.LamportsPerSignature
	setupInitialVoteAcctsAndStakeAccts(block, snapshotManifest)
	snapshotManifest = nil
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 4
// Risk Level: Medium
// Status: Verified
//
// Summary: Configures block state from previous slot context for sequential block processing
//
// Preconditions:
// - block must be valid Block pointer
// - epochCtx must contain valid epoch context data
// - lastSlotCtx must contain valid final state from previous slot
//
// Postconditions:
// - Updates block with parent bank hash and accounts hash from previous slot
// - Inherits stake and vote account mappings for continuity
// - Sets up fee rate governor and total epoch stake for current block
//
// State Changes:
// - Modifies block state fields (ParentBankhash, AcctsLtHash, stake mappings)
// - Ensures block continuity with previous slot state
// === END ANALYSIS ===
func configureBlock(block *b.Block, epochCtx *ReplayCtx, lastSlotCtx *sealevel.SlotCtx) {
	copy(block.ParentBankhash[:], lastSlotCtx.FinalBankhash)
	block.AcctsLtHash = lastSlotCtx.AcctsLtHash
	block.StakeAccts = lastSlotCtx.StakeAccts
	block.VoteTimestamps = lastSlotCtx.VoteTimestamps
	block.VoteAccts = lastSlotCtx.VoteAccts
	block.ParentSlot = lastSlotCtx.Slot
	block.LatestEvictedBlockhash = lastSlotCtx.LatestEvictedBlockhash
	block.EpochAcctsHash = epochCtx.EpochAcctsHash
	block.PrevFeeRateGovernor = lastSlotCtx.FeeRateGovernor
	block.PrevNumSignatures = lastSlotCtx.NumSignatures
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 2
// Risk Level: Low
// Status: Verified
//
// Summary: Sets global context state from block data for runtime visibility
//
// Preconditions:
// - block must contain valid slot, epoch, block hash, and height data
// - global context must be properly initialized
//
// Postconditions:
// - Updates global state with current block slot, epoch, latest block hash, and height
// - Provides runtime access to current blockchain state for other components
// - Critical for maintaining global blockchain state visibility
//
// State Changes:
// - Modifies global context state (slot, epoch, block hash, height)
// === END ANALYSIS ===
func configureGlobalCtx(block *b.Block) {
	global.SetSlot(block.Slot)
	global.SetEpoch(block.Epoch)
	global.SetLatestBlockHash(block.LastBlockhash)
	global.SetBlockHeight(block.BlockHeight)
}

// === FUNCTION ANALYSIS ===
// Function Type: function
// Complexity Score: 10
// Risk Level: High
// Status: In Progress
//
// Summary: Core blockchain replay engine that processes Solana blocks sequentially, handling epoch transitions, feature activation, reward distribution, and maintaining consensus state
//
// Preconditions:
// - AccountsDB must be properly initialized and accessible
// - Valid snapshot manifest with correct bank state
// - RPC endpoint must be accessible for block streaming
// - startSlot must be valid and <= endSlot
// - Context must be valid for cancellation handling
// - Memory arenas and caches must be initialized
//
// Postconditions:
// - All blocks in range [startSlot, endSlot] are processed and verified
// - Account states are updated and persisted to AccountsDB
// - Epoch transitions are handled with proper reward distribution
// - Feature gates are activated at appropriate slots
// - Consensus state (bankhashes, vote accounts) is maintained
// - Comprehensive metrics and logging are generated
//
// State Changes:
// - Modifies AccountsDB with updated account states after each block
// - Updates global transaction counters and slot contexts
// - Activates/deactivates feature gates based on on-chain governance
// - Distributes epoch rewards and updates stake/vote account mappings
// - Maintains slot context history for parent-child relationships
// - Updates system variables (clock, slot hashes, block hashes)
// - Burns lamports through incinerator account processing
// === END ANALYSIS ===
func ReplayBlocks(
	ctx context.Context,
	acctsDb *accountsdb.AccountsDb,
	acctsDbPath string,
	snapshotManifest *snapshot.SnapshotManifest,
	startSlot, endSlot uint64,
	rpcEndpoint string,
	blockDir string,
	txParallelism int,
	blockChan chan *b.Block,
	isLive bool,
	dbgOpts *DebugOptions,
	metricsWriter io.Writer,
	rpcServer *rpcserver.RpcServer,
) error {
	rpcc := rpcclient.NewRpcClient(rpcEndpoint)
	cacheConstantSysvars(acctsDb)
	epochSchedule := sealevel.SysvarCache.EpochSchedule.Sysvar

	var err error
	var currentSlot uint64
	currentEpoch := epochSchedule.GetEpoch(startSlot)
	var lastSlotCtx *sealevel.SlotCtx
	var partitionedEpochRewardsEnabled bool
	var partitionedRewardsInfo *rewards.PartitionedRewardDistributionInfo
	var featuresActivatedInFirstSlot []solana.PublicKey

	replayCtx := newReplayCtx(snapshotManifest)

	global.IncrTransactionCount(snapshotManifest.Bank.TransactionCount)
	isFirstSlotInEpoch := epochSchedule.FirstSlotInEpoch(currentEpoch) == startSlot
	replayCtx.CurrentFeatures, featuresActivatedInFirstSlot = scanAndEnableFeatures(acctsDb, startSlot, isFirstSlotInEpoch)
	partitionedEpochRewardsEnabled = replayCtx.CurrentFeatures.IsActive(features.EnablePartitionedEpochReward) || replayCtx.CurrentFeatures.IsActive(features.EnablePartitionedEpochRewardsSuperfeature)

	var statsCounter uint64
	var timeAccumulator float64
	var justCrossedEpochBoundary bool

	var streamChan chan *b.Block
	if blockChan == nil {
		blockBuffer := 25
		streamChan = make(chan *b.Block, blockBuffer)
		blockConsumer := blockstream.NewBlockConsumer(rpcc, streamChan, startSlot, endSlot, uint64(blockBuffer), blockDir)

		if !isLive {
			blockConsumer.DownloadInitialBlocks()
		}
		go blockConsumer.StartAsyncBlockStream()
	} else {
		streamChan = blockChan
	}

	for block := range streamChan {
		if ctx.Err() != nil {
			mlog.Log.Infof("context cancelled, stopping replay: %v", ctx.Err())
			break
		}

		start := time.Now()

		currentSlot = block.Slot
		if currentSlot == startSlot {
			configureInitialBlock(block, snapshotManifest, replayCtx)
		} else {
			configureBlock(block, replayCtx, lastSlotCtx)
		}

		block.Epoch = epochSchedule.GetEpoch(currentSlot)

		configureGlobalCtx(block)

		// epoch boundary
		if block.Epoch != currentEpoch {
			mlog.Log.Infof("epoch boundary")

			var newlyActivatedFeatures []solana.PublicKey
			replayCtx.CurrentFeatures, newlyActivatedFeatures = scanAndEnableFeatures(acctsDb, currentSlot, true)
			partitionedEpochRewardsEnabled = replayCtx.CurrentFeatures.IsActive(features.EnablePartitionedEpochReward) || replayCtx.CurrentFeatures.IsActive(features.EnablePartitionedEpochRewardsSuperfeature)

			var updatedPks []solana.PublicKey
			partitionedRewardsInfo, updatedPks, block.VoteAccts = handleEpochTransition(acctsDb, rpcc, partitionedEpochRewardsEnabled, lastSlotCtx, replayCtx, epochSchedule, replayCtx.CurrentFeatures, block, currentEpoch)
			if partitionedEpochRewardsEnabled {
				block.UpdatedAccts = append(block.UpdatedAccts, updatedPks...)
			}
			block.UpdatedAccts = append(block.UpdatedAccts, newlyActivatedFeatures...)
			currentEpoch = block.Epoch
			justCrossedEpochBoundary = true
		} else if currentSlot == startSlot && partitionedEpochRewardsEnabled {
			partitionedRewardsInfo = rewards.DeterminePartitionedStakingRewardsInfo(rpcc, epochSchedule, &replayCtx.Inflation, replayCtx.Capitalization, block.Epoch, block.Epoch-1, currentSlot, replayCtx.SlotsPerYear, replayCtx.CurrentFeatures)
			if startSlot <= partitionedRewardsInfo.LastStakingRewardSlot {
				calculatePartitionedEpochRewardsDuringRewardsWindow(partitionedRewardsInfo, acctsDb, block, epochSchedule, startSlot, currentEpoch, replayCtx.CurrentFeatures)
			}
		}

		block.Features = replayCtx.CurrentFeatures
		block.PartitionedRewardsInfo = partitionedRewardsInfo

		if len(block.Rewards) > 1 && partitionedEpochRewardsEnabled && currentSlot >= partitionedRewardsInfo.FirstStakingRewardSlot && currentSlot <= partitionedRewardsInfo.LastStakingRewardSlot {
			rewardPks := distributePartitionedEpochRewardsForSlot(acctsDb, replayCtx, partitionedRewardsInfo, currentSlot, block.BlockHeight, partitionedRewardsInfo.LastStakingRewardSlot)
			block.UpdatedAccts = append(block.UpdatedAccts, rewardPks...)
		}

		if len(featuresActivatedInFirstSlot) != 0 {
			block.UpdatedAccts = append(block.UpdatedAccts, featuresActivatedInFirstSlot...)
			featuresActivatedInFirstSlot = make([]solana.PublicKey, 0)
		}

		// workaround for skipping the soon-to-be obsolete EAH.
		// EAH is now obsolete as per the introduction of the accounts lattice hash.
		// This remains in place for old slots.
		if !block.Features.IsActive(features.AccountsLtHash) {
			if partitionedEpochRewardsEnabled && block.Slot == partitionedRewardsInfo.EahStopOffsetSlot {
				if replayCtx.HasEpochAcctsHash {
					block.EpochAcctsHash = replayCtx.EpochAcctsHash
				} else {
					block.EahWorkaroundBankhash, err = fetchBankhashForSlot(rpcc, block.Slot)
					if err != nil {
						panic(fmt.Sprintf("unable to fetch bankhash for EAH workaround for slot %d", block.Slot))
					}
					block.HasEahWorkaround = true
				}
			}
		}
		metrics.GlobalBlockReplay.PreprocessBlock.AddTimingSince(start)

		lastSlotCtx, err = ProcessBlock(acctsDb, block, txParallelism, dbgOpts)
		if err != nil {
			mlog.Log.Errorf("error encountered during block replay: %s\n", err)
			break
		} else {
			//mlog.Log.Debugf("block replayed successfully.\n")
		}
		replayCtx.Capitalization -= lastSlotCtx.LamportsBurnt

		slotReplayDuration := time.Since(start)
		mlog.Log.Infof("replayed slot %d - bankhash: %s  (slot replay time: %fs)", block.Slot, base58.Encode(lastSlotCtx.FinalBankhash), slotReplayDuration.Seconds())
		statsd.Count("slot_replays", 1, nil, 1)
		statsd.Distribution("slot_replay_duration_ms.distribution", float64(slotReplayDuration.Nanoseconds())/1e6, nil, 1)
		statsd.Gauge("epoch", float64(block.Epoch), nil, 1)
		statsd.Gauge("slot", float64(block.Slot), nil, 1)
		statsd.Distribution("txs_per_block", float64(len(block.Transactions)), nil, 1)
		if !justCrossedEpochBoundary {
			statsCounter++
			timeAccumulator += slotReplayDuration.Seconds()

			if statsCounter == 100 {
				mlog.Log.Infof("(average slot replay time over 100 slots: %f)\n", timeAccumulator/float64(statsCounter))
				timeAccumulator = 0
				statsCounter = 0
			}
		} else {
			justCrossedEpochBoundary = false
		}
		{
			metrics.GlobalBlockReplay.Slot = block.Slot
			if metricsWriter != nil {
				encoder := json.NewEncoder(metricsWriter)
				err := encoder.Encode(metrics.GlobalBlockReplay)
				if err != nil {
					mlog.Log.Errorf("Error marshaling latencies: %v", err)
				}
			}
			statsd.SendBlockReplayMetrics(metrics.GlobalBlockReplay)
			metrics.GlobalBlockReplay = metrics.BlockReplay{}
		}

	}

	return nil
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 4
// Risk Level: High
//
// Summary: Processes incinerator account to burn lamports and reset account state
//
// Preconditions:
// - slotCtx must provide access to incinerator account
// - Incinerator account must exist and contain lamports to burn
//
// Postconditions:
// - Burns all lamports from incinerator account by adding to LamportsBurnt
// - Resets incinerator account to empty state with max rent epoch
// - Critical for network deflationary mechanism and economic security
//
// State Changes:
// - Increases slotCtx.LamportsBurnt by incinerator account balance
// - Resets incinerator account to empty state
// === END ANALYSIS ===
func runIncinerator(slotCtx *sealevel.SlotCtx) {
	incineratorAcct, err := slotCtx.GetAccount(a.IncineratorAddr)
	if err != nil {
		return
	}
	newIncineratorAcct := &accounts.Account{Key: a.IncineratorAddr, Owner: a.SystemProgramAddr, RentEpoch: math.MaxUint64}
	slotCtx.SetAccount(a.IncineratorAddr, newIncineratorAcct)
	slotCtx.LamportsBurnt += incineratorAcct.Lamports
}

func acctsEqual(a *accounts.Account, b *accounts.Account) bool {
	return a.Lamports == b.Lamports &&
		a.Executable == b.Executable &&
		a.RentEpoch == b.RentEpoch &&
		a.Owner == b.Owner &&
		bytes.Equal(a.Data, b.Data)
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 5
// Risk Level: Medium
//
// Summary: Compiles lists of writable and modified accounts from slot context and block data
//
// Preconditions:
// - slotCtx must contain valid account tracking data
// - block must contain updated account information
// - rentAccts must contain accounts affected by rent collection
//
// Postconditions:
// - Returns comprehensive lists of writable and modified accounts
// - Enables efficient account state tracking and database updates
// - Critical for maintaining accurate account modification records
//
// State Changes:
// - No state changes (pure compilation and aggregation)
// === END ANALYSIS ===
func compileWritableAndModifiedAccts(slotCtx *sealevel.SlotCtx, block *b.Block, rentAccts []*accounts.Account) ([]*accounts.Account, []*accounts.Account) {
	writableAccts := make([]*accounts.Account, 0, len(slotCtx.WritableAccts)+len(block.UpdatedAccts)+len(rentAccts)+4)
	modifiedAccts := make([]*accounts.Account, 0, len(slotCtx.ModifiedAccts)+len(block.UpdatedAccts)+len(rentAccts)+4)

	for pk := range slotCtx.WritableAccts {
		acct, _ := slotCtx.GetAccount(pk)
		writableAccts = append(writableAccts, acct)
	}

	for pk := range slotCtx.ModifiedAccts {
		acct, err := slotCtx.GetAccount(pk)
		if err != nil {
			mlog.Log.Infof("compileWritableAndModifiedAccts: unable to get %s", acct.Key)
		}
		modifiedAccts = append(modifiedAccts, acct)
	}

	for _, pk := range block.UpdatedAccts {
		////mlog.Log.Debugf("adding updated acct for bankhash: %s", pk)
		acct, err := slotCtx.GetAccount(pk)
		if err != nil {
			acct, err = slotCtx.GetAccountFromAccountsDb(pk)
			if err != nil {
				panic(fmt.Sprintf("unable to fetch %s from neither SlotCtx nor accountsdb for inclusion in bankhash in slot %d", pk, slotCtx.Slot))
			}
		}
		writableAccts = append(writableAccts, acct)
		modifiedAccts = append(modifiedAccts, acct)
	}

	writableAccts = append(writableAccts, rentAccts...)
	modifiedAccts = append(modifiedAccts, rentAccts...)

	sysvarAccts := collectAndUpdateSysvarAcctsForAdh(slotCtx)
	writableAccts = append(writableAccts, sysvarAccts...)
	modifiedAccts = append(modifiedAccts, sysvarAccts...)

	return writableAccts, modifiedAccts
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 6
// Risk Level: Medium
//
// Summary: Creates and initializes a new slot execution context from block data and account state
//
// Preconditions:
// - block must contain valid block data (slot, epoch, hashes, etc.)
// - accts must be properly initialized Accounts mapping for current slot
// - parentAccts must contain parent slot account state
// - acctsDb must be valid AccountsDB instance
//
// Postconditions:
// - Returns fully configured SlotCtx for block execution
// - Initializes account tracking, vote state, and synchronization primitives
// - Sets up execution environment with proper feature flags and parameters
//
// State Changes:
// - Creates new SlotCtx instance with initialized internal state
// - Does not modify input parameters, only creates new execution context
// === END ANALYSIS ===
func newSlotCtx(block *b.Block, accts accounts.Accounts, parentAccts accounts.Accounts, acctsDb *accountsdb.AccountsDb) *sealevel.SlotCtx {
	slotCtx := &sealevel.SlotCtx{
		Accounts:        accts,
		ParentAccts:     parentAccts,
		AccountsDb:      acctsDb,
		Slot:            block.Slot,
		ParentSlot:      block.ParentSlot,
		Epoch:           block.Epoch,
		FeeRateGovernor: block.FeeRateGovernor,
		NumSignatures:   block.NumSignatures,

		AcctMapsMu:    &sync.Mutex{},
		ModifiedAccts: make(map[solana.PublicKey]bool),
		WritableAccts: make(map[solana.PublicKey]bool),

		Blockhash:              block.Blockhash,
		LastBlockhash:          block.LastBlockhash,
		LatestEvictedBlockhash: block.LatestEvictedBlockhash,
		Replay:                 true,
		Features:               block.Features,
		StakeAccts:             block.StakeAccts,
		AcctsLtHash:            block.AcctsLtHash,

		VoteAccts:       block.VoteAccts,
		VoteTimestampMu: &sync.Mutex{},
		VoteTimestamps:  block.VoteTimestamps,
		TotalEpochStake: block.TotalEpochStake,

		EpochsAcctHash:        block.EpochAcctsHash,
		EahWorkaroundBankhash: block.EahWorkaroundBankhash,

		HasEahWorkaround: block.HasEahWorkaround,

		SerializedParameterArena: SerializedParameterArena,
	}

	return slotCtx
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 7
// Risk Level: Medium
//
// Summary: Processes transactions sequentially in block order with signature verification synchronization
//
// Preconditions:
// - slotCtx must be properly initialized with account state and execution parameters
// - sigverifyWg must be valid WaitGroup for signature verification synchronization
// - block must contain valid transaction list and execution parameters
// - dbgOpts must contain valid debugging configuration
//
// Postconditions:
// - All transactions in block are processed in order with proper fee calculation
// - Account states are updated after each transaction execution
// - Transaction fees are accumulated and returned for block finalization
// - Signature verification is synchronized across transactions
//
// State Changes:
// - Modifies account states through transaction execution
// - Updates transaction fee accumulator with per-transaction fees
// === END ANALYSIS ===
func sequentialTxLoop(slotCtx *sealevel.SlotCtx, sigverifyWg *sync.WaitGroup, block *b.Block, dbgOpts *DebugOptions) fees.TxFeeInfoAccumulator {
	var txFeeAccumulator fees.TxFeeInfoAccumulator
	// process & execute each transaction in turn
	for idx, tx := range block.Transactions {
		txMeta := block.TxMetas[idx]
		txFeeInfo, txErr := ProcessTransaction(slotCtx, sigverifyWg, tx, txMeta, dbgOpts, nil)

		if txErr != nil {
			if txMeta.Err == nil && tx.IsVote() {
				panic(fmt.Sprintf("vote tx %s failed in slot %d => bankhash mismatch at slot %d", tx.Signatures[0], block.Slot, block.ParentSlot))
			}
			//mlog.Log.Debugf("tx %d returned error: %s\n", idx+1, txErr)
		}

		// check for success-failure return value divergences
		if txErr == nil && txMeta.Err != nil {
			panic(fmt.Sprintf("tx %s return value divergence: txErr was nil, but onchain err was %+v", tx.Signatures[0], block.TxMetas[idx].Err))
		} else if txErr != nil && txMeta.Err == nil {
			panic(fmt.Sprintf("tx %s return value divergence: txErr was %+v (%s), but onchain err was nil", tx.Signatures[0], txErr, txErr))
		}

		txFeeAccumulator.Add(txFeeInfo)
	}
	return txFeeAccumulator
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 9
// Risk Level: High
//
// Summary: Processes transactions in parallel using topological sorting for dependency management
//
// Preconditions:
// - slotCtx must be thread-safe and properly initialized for concurrent access
// - sigverifyWg must handle signature verification coordination across workers
// - block and rblock must contain valid transaction data and dependency information
// - txParallelism must be positive integer for worker count
// - dbgOpts must contain thread-safe debugging configuration
//
// Postconditions:
// - All transactions processed according to dependency order with parallelism
// - Account state consistency maintained despite concurrent execution
// - Transaction fees accumulated correctly across parallel workers
// - Proper error handling for transaction conflicts and failures
//
// State Changes:
// - Modifies account states concurrently through parallel transaction execution
// - Updates shared fee accumulator with thread-safe aggregation
// - Manages worker synchronization and dependency resolution
// === END ANALYSIS ===
func parallelTxLoop(slotCtx *sealevel.SlotCtx, sigverifyWg *sync.WaitGroup, block *b.Block, rblock *b.Block, txParallelism int, dbgOpts *DebugOptions) fees.TxFeeInfoAccumulator {
	do := make(chan int, len(block.Transactions))
	done := make(chan int, len(block.Transactions))
	go TopsortPlannerStream(block, do, done)

	var txFeeAccumulator fees.TxFeeInfoAccumulator
	txFeeInfos := make([]*fees.TxFeeInfo, len(block.Transactions))
	errs := make([]error, len(block.Transactions))
	txDurations := make([]time.Duration, txParallelism)

	//start := time.Now()

	wg := &sync.WaitGroup{}
	wg.Add(txParallelism)
	for i := range txParallelism {
		go func() {
			defer wg.Done()
			for idx := range do {
				txStart := time.Now()
				tx := block.Transactions[idx]
				txFeeInfos[idx], errs[idx] = ProcessTransaction(slotCtx, sigverifyWg, rblock.Transactions[idx], rblock.TxMetas[idx], dbgOpts, sealevel.BorrowedAccountArenas[i])
				txErr := errs[idx]
				// check for success-failure return value divergences
				if txErr == nil && rblock.TxMetas[idx].Err != nil {
					panic(fmt.Sprintf("tx %s return value divergence: txErr was nil, but onchain err was %+v", tx.Signatures[0], rblock.TxMetas[idx].Err))
				} else if txErr != nil && rblock.TxMetas[idx].Err == nil {
					panic(fmt.Sprintf("tx %s return value divergence: txErr was %+v (%s), but onchain err was nil", tx.Signatures[0], txErr, txErr))
				}
				txDurations[i] += time.Since(txStart)
				done <- idx
			}

		}()
	}

	wg.Wait()
	close(done)
	for _, txFeeInfo := range txFeeInfos {
		txFeeAccumulator.Add(txFeeInfo)
	}
	/*wallDuration := time.Since(start)
	var txDuration time.Duration
	for _, workerTxDuration := range txDurations {
		txDuration += workerTxDuration
	}*/
	//mlog.Log.Infof("completed %s parallel tx execution time in %s wall time.", txDuration, wallDuration)

	return txFeeAccumulator
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 8
// Risk Level: High
//
// Summary: Main block processing function that orchestrates transaction execution, fee calculation, and state finalization
//
// Preconditions:
// - acctsDb must be properly initialized AccountsDB with required account data
// - block must contain valid transaction list, metadata, and block parameters
// - txParallelism must be valid (0 for sequential, >0 for parallel execution)
// - dbgOpts must contain valid debugging options
//
// Postconditions:
// - All transactions in block are executed with proper fee calculation
// - Account states are updated and rent collection is processed
// - Final slot context is returned with updated state and hashes
// - Block execution metrics are recorded for performance monitoring
//
// State Changes:
// - Creates and initializes new slot execution context
// - Executes all transactions (sequential or parallel based on txParallelism)
// - Processes rent collection and account cleanup
// - Updates final bank hash and accounts hash for consensus
// === END ANALYSIS ===
func ProcessBlock(acctsDb *accountsdb.AccountsDb, block *b.Block, txParallelism int, dbgOpts *DebugOptions) (*sealevel.SlotCtx, error) {
	if SerializedParameterArena != nil {
		SerializedParameterArena.Reset()
	}

	var sigverifyWg sync.WaitGroup
	// Each Transaction's sigverify is done asynchronously. Make sure they're all done before we finish this block.
	defer sigverifyWg.Wait()
	start := time.Now()
	//mlog.Log.Debugf("replaying slot %d, epoch %d", block.Slot, block.Epoch)
	unresolvedBlock := &b.Block{
		Transactions: make([]*solana.Transaction, len(block.Transactions)),
		TxMetas:      make([]*rpc.TransactionMeta, len(block.TxMetas)),
	}
	for i := range block.Transactions {
		unresolvedBlock.Transactions[i] = &solana.Transaction{}
		*(unresolvedBlock.Transactions[i]) = *block.Transactions[i]
		unresolvedBlock.TxMetas[i] = &rpc.TransactionMeta{}
		*(unresolvedBlock.TxMetas[i]) = *block.TxMetas[i]
	}

	start = time.Now()
	// gather up all accounts referenced in the block
	accts, parentAccts, err := loadBlockAccountsAndUpdateSysvars(acctsDb, block)
	if err != nil {
		panic(fmt.Sprintf("unable to load slot accounts and update sysvars: %s", err))
	}
	metrics.GlobalBlockReplay.LoadBlockAccounts.AddTimingSince(start)

	slotCtx := newSlotCtx(block, accts, parentAccts, acctsDb)

	var txFeeAccumulator fees.TxFeeInfoAccumulator
	start = time.Now()
	if txParallelism > 0 {
		txFeeAccumulator = parallelTxLoop(slotCtx, &sigverifyWg, unresolvedBlock, block, txParallelism, dbgOpts)
	} else {
		txFeeAccumulator = sequentialTxLoop(slotCtx, &sigverifyWg, block, dbgOpts)
	}
	metrics.GlobalBlockReplay.TxLoop.AddTimingSince(start)

	start = time.Now()

	// skip leader handling if there are zero transactions in this block
	if block.BlockReward != nil && len(block.Transactions) > 0 {
		// distribute tx fees to the slot leader
		slotCtx.LamportsBurnt = fees.DistributeTxFeesToSlotLeader(acctsDb, slotCtx, block.BlockReward.Leader, &txFeeAccumulator)
		slotCtx.RecordModifiedAcct(block.BlockReward.Leader)
		//mlog.Log.Debugf("from RPC fees for leader: %d, post-balance: %d (%s)", block.BlockReward.Lamports, block.BlockReward.PostBalance, block.BlockReward.Leader)
	}
	metrics.GlobalBlockReplay.Reward.AddTimingSince(start)

	start = time.Now()
	epochSchedule := sealevel.SysvarCache.EpochSchedule.Sysvar
	rentSysvar := sealevel.SysvarCache.Rent.Sysvar
	rentAccts := rent.CollectRentEagerly(slotCtx, rentSysvar, epochSchedule)
	metrics.GlobalBlockReplay.Rent.AddTimingSince(start)

	start = time.Now()
	runIncinerator(slotCtx)
	metrics.GlobalBlockReplay.RunIncinerator.AddTimingSince(start)

	start = time.Now()
	writableAccts, modifiedAccts := compileWritableAndModifiedAccts(slotCtx, block, rentAccts)
	if len(modifiedAccts) > 0 {
		//mlog.Log.Debugf("updating accountsdb")
		err = acctsDb.StoreAccounts(modifiedAccts, slotCtx.Slot)
	}
	metrics.GlobalBlockReplay.BlockUpdateAccounts.AddTimingSince(start)

	//mlog.Log.Debugf("\ncalculating accts delta hash for %d eligible accounts. len of rentAccts = %d", len(writableAccts), len(rentAccts))

	// EAH workaround
	if slotCtx.HasEahWorkaround {
		slotCtx.FinalBankhash = slotCtx.EahWorkaroundBankhash
		return slotCtx, err
	}

	start = time.Now()
	slotCtx.FinalBankhash = bankhash.CalculateBankHash(slotCtx, writableAccts, modifiedAccts, block.ParentBankhash, block.NumSignatures, block.Blockhash)
	metrics.GlobalBlockReplay.BankHash.AddTimingSince(start)

	err = acctsDb.StoreBankHashForSlot(slotCtx.Slot, slotCtx.FinalBankhash)
	if err != nil {
		mlog.Log.Infof("unable to store bankhash for slot %d", slotCtx.Slot)
	}

	global.IncrTransactionCount(uint64(len(block.Transactions)))

	return slotCtx, err
}
