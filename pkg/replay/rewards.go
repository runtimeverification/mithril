package replay

import (
	"bytes"
	"fmt"

	"github.com/Overclock-Validator/mithril/pkg/accounts"
	"github.com/Overclock-Validator/mithril/pkg/accountsdb"
	"github.com/Overclock-Validator/mithril/pkg/block"
	"github.com/Overclock-Validator/mithril/pkg/features"

	//"github.com/Overclock-Validator/mithril/pkg/mlog"
	"github.com/Overclock-Validator/mithril/pkg/rewards"
	"github.com/Overclock-Validator/mithril/pkg/rpcclient"
	"github.com/Overclock-Validator/mithril/pkg/safemath"
	"github.com/Overclock-Validator/mithril/pkg/sealevel"
	"github.com/Overclock-Validator/mithril/pkg/util"
	"github.com/Overclock-Validator/wide"
	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"
)

// === FUNCTION ANALYSIS ===
// Complexity Score: 4
// Risk Level: Medium
//
// Summary: Determines epoch when stake warmup/cooldown rate reduction feature becomes active
//
// Preconditions:
// - epochSchedule must contain valid epoch scheduling parameters
// - f must be initialized Features instance
//
// Postconditions:
// - Returns pointer to epoch number when feature activates
// - Currently hardcoded to return epoch 565
// - Used for stake delegation timing calculations
//
// State Changes:
// - No state changes (calculation only)
// === END ANALYSIS ===
func newWarmupCooldownRateEpoch(epochSchedule *sealevel.SysvarEpochSchedule, f *features.Features) *uint64 {
	/*slot, existed := f.ActivationSlot(features.ReduceStakeWarmupCooldown)
	if !existed {
		return nil
	}

	epoch := epochSchedule.GetEpoch(slot)*/
	epoch := uint64(565)
	return &epoch
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 9
// Risk Level: High
//
// Summary: Calculates and applies partitioned epoch rewards during the rewards distribution window
//
// Preconditions:
// - partitionedRewardsInfo must be initialized reward distribution structure
// - acctsDb must provide valid account database access
// - block must contain current block information
// - epochSchedule must contain valid epoch parameters
// - slot, epoch must be valid blockchain coordinates
// - f must be initialized features instance
//
// Postconditions:
// - Processes stake and vote account rewards for the epoch
// - Updates partitioned reward distribution state
// - Applies rewards calculations based on stake history
// - Critical for validator and delegator reward distribution
//
// State Changes:
// - Modifies partitionedRewardsInfo state
// - Updates account balances through reward application
// === END ANALYSIS ===
func calculatePartitionedEpochRewardsDuringRewardsWindow(partitionedRewardsInfo *rewards.PartitionedRewardDistributionInfo, acctsDb *accountsdb.AccountsDb, block *block.Block, epochSchedule *sealevel.SysvarEpochSchedule, slot uint64, epoch uint64, f *features.Features) {
	stakeHistoryAcct, err := acctsDb.GetAccount(slot, sealevel.SysvarStakeHistoryAddr)
	if err != nil {
		panic(fmt.Sprintf("unable to retrieve stakehistory sysvar: %s", err))
	}

	decoder := bin.NewBinDecoder(stakeHistoryAcct.Data)
	var stakeHistory sealevel.SysvarStakeHistory
	stakeHistory.MustUnmarshalWithDecoder(decoder)

	epochRewardsAcct, err := acctsDb.GetAccount(slot, sealevel.SysvarEpochRewardsAddr)
	if err != nil {
		panic(fmt.Sprintf("unable to retrieve epochrewards sysvar: %s", err))
	}

	decoder = bin.NewBinDecoder(epochRewardsAcct.Data)
	var epochRewards sealevel.SysvarEpochRewards
	epochRewards.MustUnmarshalWithDecoder(decoder)

	newWarmupCooldownRateEpoch := newWarmupCooldownRateEpoch(epochSchedule, f)
	var points wide.Uint128
	points, partitionedRewardsInfo.RewardPartitions = rewards.CalculateTotalPointsAndPartitionsDuringRewardsWindow(acctsDb, epochRewards.ParentBlockhash, block.StakeAccts, slot, partitionedRewardsInfo.NumRewardPartitions, &stakeHistory, newWarmupCooldownRateEpoch, f)

	totalRewards := partitionedRewardsInfo.TotalStakingRewards
	pointValue := rewards.PointValue{Rewards: totalRewards, Points: points}
	partitionedRewardsInfo.StakingRewards = rewards.CalculateStakeRewardsDuringRewardsWindow(acctsDb, block.StakeAccts, &stakeHistory, slot, epoch-1, pointValue, newWarmupCooldownRateEpoch, f)
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 8
// Risk Level: High
//
// Summary: Initiates partitioned epoch rewards distribution by calculating rewards and setting up distribution state
//
// Preconditions:
// - acctsDb must have all stake and vote accounts loaded for reward calculations
// - slotCtx must contain valid end-of-epoch state
// - stakeHistory must have accurate historical stake data
// - epochCtx must contain inflation parameters and capitalization data
// - epochSchedule must have valid epoch timing data
// - rpcc must be connected for reward calculations
// - block must contain valid reward partitions and block height
// - f must have current feature activation state
//
// Postconditions:
// - Distributes voting rewards immediately to vote accounts
// - Calculates and partitions staking rewards for gradual distribution
// - Initializes epoch rewards sysvar with distribution parameters
// - Returns partitioned rewards info and updated account public keys
//
// State Changes:
// - Updates vote accounts with immediate voting rewards
// - Creates/updates epoch rewards sysvar in AccountsDB
// - Modifies epoch context capitalization
// - Sets up partitioned reward distribution state
// === END ANALYSIS ===
func beginPartitionedEpochRewardsDistribution(acctsDb *accountsdb.AccountsDb, slotCtx *sealevel.SlotCtx, stakeHistory *sealevel.SysvarStakeHistory, epochCtx *ReplayCtx, epochSchedule *sealevel.SysvarEpochSchedule, rpcc *rpcclient.RpcClient, block *block.Block, f *features.Features, epoch uint64, slot uint64) (*rewards.PartitionedRewardDistributionInfo, []solana.PublicKey) {
	rewardPks, voteRewardsDistributed := rewards.DistributeVotingRewards(acctsDb, block.Rewards, slot)
	partitionedRewardsInfo := rewards.DeterminePartitionedStakingRewardsInfo(rpcc, epochSchedule, &epochCtx.Inflation, epochCtx.Capitalization, epoch, epoch-1, slot, epochCtx.SlotsPerYear, f)

	var totalRewards uint64
	if f.IsActive(features.EnablePartitionedEpochReward) {
		var err error
		totalRewards, err = safemath.CheckedAddU64(voteRewardsDistributed, partitionedRewardsInfo.TotalStakingRewards)
		if err != nil {
			panic("overflow calculating total rewards")
		}
	} else {
		totalRewards = partitionedRewardsInfo.TotalStakingRewards
	}

	newWarmupCooldownRateEpoch := newWarmupCooldownRateEpoch(epochSchedule, f)
	var points wide.Uint128
	points, partitionedRewardsInfo.RewardPartitions = rewards.CalculateTotalPointsAndPartitions(acctsDb, slotCtx, slot, block.NumRewardPartitions, stakeHistory, newWarmupCooldownRateEpoch)
	pointValue := rewards.PointValue{Rewards: totalRewards, Points: points}

	partitionedRewardsInfo.StakingRewards = rewards.CalculateStakeRewards(acctsDb, slotCtx, stakeHistory, slot, epoch-1, pointValue, newWarmupCooldownRateEpoch, slotCtx.Features)

	newEpochRewards := sealevel.SysvarEpochRewards{DistributionStartingBlockHeight: block.BlockHeight + 1,
		NumPartitions: block.NumRewardPartitions, ParentBlockhash: block.LastBlockhash,
		TotalRewards: totalRewards, DistributedRewards: voteRewardsDistributed, TotalPoints: points, Active: true}

	//mlog.Log.Debugf("epoch rewards initial: %s", newEpochRewards)

	epochRewardsAcct, err := acctsDb.GetAccount(slot, sealevel.SysvarEpochRewardsAddr)
	if err != nil {
		panic(fmt.Sprintf("unable to get EpochRewards from acctsdb: %s", err))
	}

	writer := new(bytes.Buffer)
	encoder := bin.NewBinEncoder(writer)
	newEpochRewards.MustMarshalWithEncoder(encoder)
	copy(epochRewardsAcct.Data, writer.Bytes())

	err = acctsDb.StoreAccounts([]*accounts.Account{epochRewardsAcct}, slot)
	if err != nil {
		panic(fmt.Sprintf("unable to update EpochRewards sysvar to acctsdb: %s", err))
	}

	rewardPks = append(rewardPks, sealevel.SysvarEpochRewardsAddr)
	epochCtx.Capitalization += voteRewardsDistributed

	return partitionedRewardsInfo, rewardPks
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 7
// Risk Level: Medium
//
// Summary: Distributes a partition of staking rewards during the reward distribution window
//
// Preconditions:
// - acctsDb must have epoch rewards sysvar and target stake accounts loaded
// - epochCtx must contain valid reward calculation context
// - partitionedEpochRewardsInfo must contain valid reward partitions and staking rewards
// - currentSlot must be within the rewards distribution window
// - currentBlockHeight must align with reward distribution schedule
// - lastRewardsDistributionSlot must be accurate for window completion detection
//
// Postconditions:
// - Distributes rewards to stake accounts in current partition
// - Updates epoch rewards sysvar with distributed amount
// - Marks rewards as inactive if distribution window complete
// - Returns list of accounts that received rewards
//
// State Changes:
// - Updates stake accounts with distributed rewards
// - Modifies epoch rewards sysvar distributed amount and active status
// - Updates epoch context capitalization with distributed rewards
// === END ANALYSIS ===
func distributePartitionedEpochRewardsForSlot(acctsDb *accountsdb.AccountsDb, epochCtx *ReplayCtx, partitionedEpochRewardsInfo *rewards.PartitionedRewardDistributionInfo, currentSlot uint64, currentBlockHeight uint64, lastRewardsDistributionSlot uint64) []solana.PublicKey {
	epochRewardsAcct, err := acctsDb.GetAccount(currentSlot, sealevel.SysvarEpochRewardsAddr)
	if err != nil {
		panic(fmt.Sprintf("unable to get EpochRewards from acctsdb: %s", err))
	}

	var epochRewards sealevel.SysvarEpochRewards

	decoder := bin.NewBinDecoder(epochRewardsAcct.Data)
	epochRewards.MustUnmarshalWithDecoder(decoder)

	partitionIdx := currentBlockHeight - epochRewards.DistributionStartingBlockHeight
	distributedPks, distributedLamports := rewards.DistributeStakingRewardsForPartition(acctsDb, partitionedEpochRewardsInfo.RewardPartitions[partitionIdx], partitionedEpochRewardsInfo.StakingRewards, currentSlot)

	epochRewards.Distribute(distributedLamports)

	if currentSlot == lastRewardsDistributionSlot {
		epochRewards.Active = false
	}

	//mlog.Log.Debugf("epoch rewards update: %s", epochRewards)

	writer := new(bytes.Buffer)
	encoder := bin.NewBinEncoder(writer)
	epochRewards.MustMarshalWithEncoder(encoder)
	copy(epochRewardsAcct.Data, writer.Bytes())

	err = acctsDb.StoreAccounts([]*accounts.Account{epochRewardsAcct}, currentSlot)
	if err != nil {
		panic(fmt.Sprintf("unable to update EpochRewards sysvar to acctsdb: %s", err))
	}

	//mlog.Log.Debugf("distributePartitionedEpochRewards: slot %d, using partitionIdx %d (partitionedEpochRewardsInfo.FirstStakingRewardSlot = %d)", currentSlot, partitionIdx, partitionedEpochRewardsInfo.FirstStakingRewardSlot)
	rewardPks := make([]solana.PublicKey, 0, len(distributedPks)+1)
	rewardPks = append(rewardPks, distributedPks...)
	rewardPks = append(rewardPks, sealevel.SysvarEpochRewardsAddr)
	rewardPks = util.DedupePubkeys(rewardPks)

	epochCtx.Capitalization += distributedLamports

	return rewardPks
}
