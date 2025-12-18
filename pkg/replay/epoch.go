package replay

import (
	"bytes"
	"fmt"
	"sync"

	"github.com/Overclock-Validator/mithril/pkg/accounts"
	"github.com/Overclock-Validator/mithril/pkg/accountsdb"
	"github.com/Overclock-Validator/mithril/pkg/block"
	"github.com/Overclock-Validator/mithril/pkg/features"
	"github.com/Overclock-Validator/mithril/pkg/rewards"
	"github.com/Overclock-Validator/mithril/pkg/rpcclient"
	"github.com/Overclock-Validator/mithril/pkg/sealevel"
	"github.com/Overclock-Validator/mithril/pkg/snapshot"
	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"
	"github.com/panjf2000/ants/v2"
)

// === STRUCT ANALYSIS ===
// Complexity Score: 6
// Risk Level: High
//
// Summary: Replay execution context containing epoch-level state for blockchain replay operations
//
// Preconditions:
// - CurrentFeatures must contain active feature flags for the epoch
// - Capitalization must reflect total network stake value
// - Inflation parameters must be valid economic settings
// - EpochAcctsHash should be present for recent epochs
//
// Postconditions:
// - Provides complete economic and feature context for epoch processing
// - Enables accurate historical replay with proper inflation calculations
// - Critical for validator rewards and stake account processing
//
// State Changes:
// - Modified during epoch transitions and feature activation
// === END ANALYSIS ===
type ReplayCtx struct {
	CurrentFeatures   *features.Features
	Capitalization    uint64
	Inflation         rewards.Inflation
	SlotsPerYear      float64
	EpochAcctsHash    []byte
	HasEpochAcctsHash bool
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 5
// Risk Level: Medium
// Status: Reviewed
//
// Summary: Creates ReplayCtx from snapshot manifest with economic parameters initialization
//
// Preconditions:
// - snapshotManifest must contain valid bank state and economic parameters
// - Inflation and capitalization values must be properly set
//
// Postconditions:
// - Returns initialized ReplayCtx with economic state from snapshot
// - Sets epoch account hash if available in manifest
// - Provides foundation for accurate historical replay
//
// State Changes:
// - Allocates and initializes new ReplayCtx structure
// === END ANALYSIS ===
func newReplayCtx(snapshotManifest *snapshot.SnapshotManifest) *ReplayCtx {
	epochCtx := new(ReplayCtx)
	epochCtx.Capitalization = snapshotManifest.Bank.Capitalization
	epochCtx.Inflation = snapshotManifest.Bank.Inflation
	epochCtx.SlotsPerYear = snapshotManifest.Bank.SlotsPerYear

	if snapshotManifest.EpochAccountHash != [32]byte{} {
		epochCtx.HasEpochAcctsHash = true
		epochCtx.EpochAcctsHash = snapshotManifest.EpochAccountHash[:]
	}

	return epochCtx
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 8
// Risk Level: High
//
// Summary: Updates stake history sysvar for epoch transition with complete historical stake tracking
//
// Preconditions:
// - acctsDb must provide valid account database access
// - prevSlotCtx must contain previous slot execution context
// - targetEpoch must be valid epoch number for transition
//
// Postconditions:
// - Updates stake history sysvar with current epoch stake information
// - Returns updated SysvarStakeHistory for use in reward calculations
// - Critical for accurate stake delegation and reward distribution
// - Maintains historical stake data for warming/cooling calculations
//
// State Changes:
// - Modifies stake history sysvar account data
// - Updates persistent stake history state
// === END ANALYSIS ===
func updateStakeHistorySysvar(acctsDb *accountsdb.AccountsDb, prevSlotCtx *sealevel.SlotCtx, targetEpoch uint64) *sealevel.SysvarStakeHistory {
	stakeHistoryAcct, err := prevSlotCtx.GetAccount(sealevel.SysvarStakeHistoryAddr)
	if err != nil {
		stakeHistoryAcct, err = acctsDb.GetAccount(prevSlotCtx.Slot, sealevel.SysvarStakeHistoryAddr)
		if err != nil {
			panic(fmt.Sprintf("unable to retrieve stakehistory sysvar: %s", err))
		}
	}

	decoder := bin.NewBinDecoder(stakeHistoryAcct.Data)
	var stakeHistory sealevel.SysvarStakeHistory
	stakeHistory.MustUnmarshalWithDecoder(decoder)

	newRateActivationEpoch := newWarmupCooldownRateEpoch(nil, nil)
	var accumulatorStakeHistoryEntry sealevel.StakeHistoryEntry

	for stakePubkey := range prevSlotCtx.StakeAccts {
		stakeAcct, err := prevSlotCtx.GetAccount(stakePubkey)
		if err != nil {
			stakeAcct, err = acctsDb.GetAccount(prevSlotCtx.Slot, stakePubkey)
			if err != nil {
				panic(fmt.Sprintf("unable to retrieve staking account: %s", err))
			}
		}

		stakeState, err := sealevel.UnmarshalStakeState(stakeAcct.Data)
		if err != nil {
			continue
		}

		if stakeState.Status != sealevel.StakeStateV2StatusStake {
			continue
		}

		if stakeState.Stake.Stake.Delegation.StakeLamports == 0 {
			continue
		}

		delegation := stakeState.Stake.Stake.Delegation
		stakeHistoryEntry := delegation.StakeActivatingAndDeactivating(targetEpoch, stakeHistory, newRateActivationEpoch)

		accumulatorStakeHistoryEntry.Effective += stakeHistoryEntry.Effective
		accumulatorStakeHistoryEntry.Activating += stakeHistoryEntry.Activating
		accumulatorStakeHistoryEntry.Deactivating += stakeHistoryEntry.Deactivating
	}

	stakeHistory.Update(targetEpoch, accumulatorStakeHistoryEntry)

	buf := new(bytes.Buffer)
	encoder := bin.NewBinEncoder(buf)
	stakeHistory.MarshalWithEncoder(encoder)

	newStakeHistoryBytes := buf.Bytes()
	copy(stakeHistoryAcct.Data, newStakeHistoryBytes)

	err = acctsDb.StoreAccounts([]*accounts.Account{stakeHistoryAcct}, prevSlotCtx.Slot)
	if err != nil {
		panic(fmt.Sprintf("error storing new StakeHistory sysvar to accountsdb: %s", err))
	}

	return &stakeHistory
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 9
// Risk Level: High
//
// Summary: Refreshes vote account cache with parallel stake account processing for new epoch
//
// Preconditions:
// - prevSlotCtx must contain valid stake account mappings
// - acctsDb must provide access to all stake accounts
// - stakeHistory must contain historical stake information
// - newEpoch and newRateActivationEpoch must be valid epoch numbers
//
// Postconditions:
// - Returns mapping of vote accounts to their total delegated stake
// - Processes all active stake accounts in parallel using worker pool
// - Calculates effective stake for each validator in new epoch
// - Critical for validator rewards calculation and consensus participation
//
// State Changes:
// - No persistent state changes (computes cache mapping only)
// === END ANALYSIS ===
func refreshVoteAcctsCache(prevSlotCtx *sealevel.SlotCtx, acctsDb *accountsdb.AccountsDb, stakeHistory *sealevel.SysvarStakeHistory, newEpoch uint64, newRateActivationEpoch *uint64) map[solana.PublicKey]uint64 {
	voteAcctStakes := make(map[solana.PublicKey]uint64)

	var mu sync.Mutex
	var wg sync.WaitGroup

	workerPool, _ := ants.NewPoolWithFunc(10000, func(i interface{}) {
		defer wg.Done()

		stakePk := i.(solana.PublicKey)
		stakeAcct, err := acctsDb.GetAccount(0, stakePk)
		if err != nil {
			panic(fmt.Sprintf("unable to get stake acct %s from accountsdb whilst refreshing vote accts cache", stakePk))
		}

		stakeState, err := sealevel.UnmarshalStakeState(stakeAcct.Data)
		if err != nil {
			return
		}

		votePk := stakeState.Stake.Stake.Delegation.VoterPubkey
		stakeLamports := stakeState.Stake.Stake.Delegation.Stake(newEpoch, *stakeHistory, newRateActivationEpoch)

		mu.Lock()
		voteAcctStakes[votePk] += stakeLamports
		mu.Unlock()
	})

	for stakePk, valid := range prevSlotCtx.StakeAccts {
		if !valid {
			continue
		}
		wg.Add(1)
		workerPool.Invoke(stakePk)
	}

	wg.Wait()
	workerPool.Release()
	ants.Release()

	newVoteAccts := make(map[solana.PublicKey]uint64, len(prevSlotCtx.VoteAccts))
	for voteAcctPk := range prevSlotCtx.VoteAccts {
		newVoteAccts[voteAcctPk] = voteAcctStakes[voteAcctPk]
	}

	return newVoteAccts
}

const numSlotsPerEpoch = 432000

// === FUNCTION ANALYSIS ===
// Complexity Score: 9
// Risk Level: High
//
// Summary: Orchestrates epoch transition including stake history update, vote cache refresh, and reward distribution
//
// Preconditions:
// - acctsDb must have all necessary stake and vote accounts loaded
// - rpcc must be connected for partitioned rewards calculations
// - prevSlotCtx must contain valid end-of-epoch state
// - replayCtx must have epoch context data for rewards calculation
// - epochSchedule must contain valid epoch timing parameters
// - f must have current feature activation state
// - block must be the last block of current epoch
//
// Postconditions:
// - Updates stake history sysvar for new epoch
// - Refreshes vote accounts cache with new epoch stakes
// - Distributes epoch rewards (partitioned or legacy mode)
// - Returns reward distribution info and updated account lists
//
// State Changes:
// - Modifies stake history sysvar in AccountsDB
// - Updates vote accounts cache with new epoch stakes
// - Creates/updates reward accounts for partitioned rewards
// - Modifies account states through reward distribution
// === END ANALYSIS ===
func handleEpochTransition(acctsDb *accountsdb.AccountsDb, rpcc *rpcclient.RpcClient, partitionedEpochRewards bool, prevSlotCtx *sealevel.SlotCtx, replayCtx *ReplayCtx, epochSchedule *sealevel.SysvarEpochSchedule, f *features.Features, block *block.Block, epoch uint64) (*rewards.PartitionedRewardDistributionInfo, []solana.PublicKey, map[solana.PublicKey]uint64) {
	stakeHistory := updateStakeHistorySysvar(acctsDb, prevSlotCtx, epoch)

	var partitionedRewardsInfo *rewards.PartitionedRewardDistributionInfo
	newEpoch := epoch + 1
	firstSlotInEpoch := epochSchedule.FirstSlotInEpoch(newEpoch)
	newWarmupCooldownRateEpoch := newWarmupCooldownRateEpoch(epochSchedule, f)

	updatedVoteCache := refreshVoteAcctsCache(prevSlotCtx, acctsDb, stakeHistory, newEpoch, newWarmupCooldownRateEpoch)

	var updatedAcctsPks []solana.PublicKey
	if partitionedEpochRewards {
		partitionedRewardsInfo, updatedAcctsPks = beginPartitionedEpochRewardsDistribution(acctsDb, prevSlotCtx, stakeHistory, replayCtx, epochSchedule, rpcc, block, f, newEpoch, firstSlotInEpoch)
	} else {
		rewards.DistributeVotingRewards(acctsDb, block.Rewards, firstSlotInEpoch)
		_, credits, _ := rewards.CalculateRewardPointsCreditsAndPartitions(acctsDb, prevSlotCtx, firstSlotInEpoch, 0, stakeHistory, newWarmupCooldownRateEpoch)
		rewards.DistributeStakingRewards(acctsDb, block.Rewards, credits, firstSlotInEpoch)
	}

	updatedAcctsPks = append(updatedAcctsPks, sealevel.SysvarStakeHistoryAddr)

	return partitionedRewardsInfo, updatedAcctsPks, updatedVoteCache
}
