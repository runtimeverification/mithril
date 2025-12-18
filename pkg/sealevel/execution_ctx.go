package sealevel

import (
	"sync"
	"time"

	"github.com/Overclock-Validator/mithril/pkg/accounts"
	"github.com/Overclock-Validator/mithril/pkg/accountsdb"
	a "github.com/Overclock-Validator/mithril/pkg/addresses"
	"github.com/Overclock-Validator/mithril/pkg/arena"
	"github.com/Overclock-Validator/mithril/pkg/cu"
	"github.com/Overclock-Validator/mithril/pkg/features"
	"github.com/Overclock-Validator/mithril/pkg/lthash"
	"github.com/Overclock-Validator/mithril/pkg/metrics"
	"github.com/gagliardetto/solana-go"
)

type ExecutionCtx struct {
	Log                      Logger
	Accounts                 accounts.Accounts
	TransactionContext       *TransactionCtx
	Features                 features.Features
	ComputeMeter             cu.ComputeMeter
	Blockhash                [32]byte
	PrevLamportsPerSignature uint64
	SlotCtx                  *SlotCtx
}

type SlotBank struct {
	PreviousSlot uint64
	BanksHash    [32]byte
}

type SlotCtx struct {
	Accounts        accounts.Accounts
	ParentAccts     accounts.Accounts
	AccountsDb      *accountsdb.AccountsDb
	FeeRateGovernor *FeeRateGovernor
	Slot            uint64
	ParentSlot      uint64
	Epoch           uint64
	AcctMapsMu      *sync.Mutex // AcctMapsMu protects the next 2 maps
	ModifiedAccts   map[solana.PublicKey]bool
	WritableAccts   map[solana.PublicKey]bool
	NumSignatures   uint64
	Blockhash       [32]byte
	LastBlockhash   [32]byte
	SlotBank        SlotBank
	Features        *features.Features
	VoteTimestampMu *sync.Mutex
	// VoteTimestampsMu protects VoteTimestamps
	VoteTimestamps         map[solana.PublicKey]BlockTimestamp
	StakeAccts             map[solana.PublicKey]bool
	VoteAccts              map[solana.PublicKey]uint64
	TotalEpochStake        uint64
	FinalBankhash          []byte
	AcctsLtHash            *lthash.LtHash
	EpochsAcctHash         []byte
	Replay                 bool
	LamportsBurnt          uint64
	EahWorkaroundBankhash  []byte
	HasEahWorkaround       bool
	LatestEvictedBlockhash [32]byte

	SerializedParameterArena *arena.Arena[byte]
}

func (execCtx *ExecutionCtx) PrepareInstruction(ix Instruction, signers []solana.PublicKey) ([]InstructionAccount, []uint64, error) {
	txCtx := execCtx.TransactionContext

	ixCtx, err := txCtx.CurrentInstructionCtx()
	if err != nil {
		return nil, nil, err
	}

	dedupInstructionAccounts := make([]InstructionAccount, 0, len(ix.Accounts))
	duplicateIndices := make([]uint64, 0, len(ix.Accounts))

	for instructionAcctIndex, accountMeta := range ix.Accounts {
		indexInTx, err := txCtx.IndexOfAccount(accountMeta.Pubkey)
		if err != nil {
			return nil, nil, err
		}

		duplicateIndex := -1
		for index, instrAcct := range dedupInstructionAccounts {
			if instrAcct.IndexInTransaction == indexInTx {
				duplicateIndex = index
				break
			}
		}

		if duplicateIndex != -1 {
			duplicateIndices = append(duplicateIndices, uint64(duplicateIndex))
			if duplicateIndex > len(dedupInstructionAccounts)-1 {
				return nil, nil, InstrErrNotEnoughAccountKeys
			}
			dedupInstructionAccounts[duplicateIndex].IsSigner = dedupInstructionAccounts[duplicateIndex].IsSigner || accountMeta.IsSigner
			dedupInstructionAccounts[duplicateIndex].IsWritable = dedupInstructionAccounts[duplicateIndex].IsWritable || accountMeta.IsWritable
		} else {
			indexInCaller, err := ixCtx.IndexOfInstructionAccount(txCtx, accountMeta.Pubkey)
			if err != nil {
				return nil, nil, err // InstructionError::MissingAccount
			}
			duplicateIndices = append(duplicateIndices, uint64(len(dedupInstructionAccounts)))

			instrAcct := InstructionAccount{IndexInTransaction: indexInTx,
				IndexInCaller: indexInCaller,
				IndexInCallee: uint64(instructionAcctIndex),
				IsSigner:      accountMeta.IsSigner,
				IsWritable:    accountMeta.IsWritable}

			dedupInstructionAccounts = append(dedupInstructionAccounts, instrAcct)
		}
	}

	for _, instructionAcct := range dedupInstructionAccounts {
		borrowedAcct, err := ixCtx.BorrowInstructionAccount(txCtx, instructionAcct.IndexInCaller)
		if err != nil {
			return nil, nil, err
		}

		// "Read-only in caller cannot become writable in callee"
		if instructionAcct.IsWritable && !borrowedAcct.IsWritable() {
			return nil, nil, InstrErrPrivilegeEscalation
		}

		// "To be signed in the callee,
		// it must be either signed in the caller or by the program"
		presentInSigners := false
		for _, addr := range signers {
			if addr == borrowedAcct.Key() {
				presentInSigners = true
				break
			}
		}
		if instructionAcct.IsSigner && !(borrowedAcct.IsSigner() || presentInSigners) {
			return nil, nil, InstrErrPrivilegeEscalation
		}
		borrowedAcct.Drop()
	}

	var instructionAccounts []InstructionAccount
	for _, duplicateIndex := range duplicateIndices {
		if duplicateIndex > uint64(len(dedupInstructionAccounts)-1) {
			return nil, nil, InstrErrNotEnoughAccountKeys
		}
		instrAcct := dedupInstructionAccounts[duplicateIndex]
		instructionAccounts = append(instructionAccounts, instrAcct)
	}

	// "Find and validate executables / program accounts"
	calleeProgramId := ix.ProgramId
	programAcctIdx, err := ixCtx.IndexOfInstructionAccount(txCtx, calleeProgramId)
	if err != nil {
		//mlog.Log.Debugf("unknown program %s", calleeProgramId)
		return nil, nil, err
	}

	borrowedProgramAcct, err := ixCtx.BorrowInstructionAccount(txCtx, programAcctIdx)
	if err != nil {
		return nil, nil, err
	}
	defer borrowedProgramAcct.Drop()

	if !borrowedProgramAcct.IsExecutable() {
		//mlog.Log.Debugf("account %s is not executable", calleeProgramId)
		return nil, nil, InstrErrAccountNotExecutable
	}

	return instructionAccounts, []uint64{borrowedProgramAcct.IndexInTransaction}, nil
}

// === METHOD ANALYSIS ===
// Complexity Score: 8
// Risk Level: High
//
// Summary: Processes instruction with account validation and program invocation
//
// Preconditions:
// - instrData must contain valid instruction data for target program
// - instructionAccts must contain properly prepared account references
// - programIndices must reference valid executable programs
//
// Postconditions:
// - Executes instruction through appropriate program (native or SBPF)
// - Validates compute budget and resource consumption
// - Updates account states based on instruction execution
// - Returns error if execution fails or limits exceeded
//
// State Changes:
// - Modifies account states through program execution
// - Updates compute meter consumption
// === END ANALYSIS ===
func (execCtx *ExecutionCtx) ProcessInstruction(instrData []byte, instructionAccts []InstructionAccount, programIndices []uint64) error {
	start := time.Now()
	nextInstrCtx, err := execCtx.TransactionContext.NextInstructionCtx()
	if err != nil {
		return err
	}
	metrics.GlobalBlockReplay.GetNextIxCtx.AddTimingSince(start)

	start = time.Now()
	nextInstrCtx.Configure(programIndices, instructionAccts, instrData)
	metrics.GlobalBlockReplay.NextIxCtxConfigure.AddTimingSince(start)

	start = time.Now()
	err = execCtx.Push()
	if err != nil {
		return err
	}
	metrics.GlobalBlockReplay.IxPush.AddTimingSince(start)

	err1 := execCtx.ExecuteInstruction()

	start = time.Now()
	err2 := execCtx.Pop()
	metrics.GlobalBlockReplay.IxPop.AddTimingSince(start)

	if err1 != nil {
		return err1
	} else if err2 != nil {
		return err2
	}

	return nil
}

// === METHOD ANALYSIS ===
// Complexity Score: 9
// Risk Level: High
//
// Summary: Main instruction execution dispatcher handling native and SBPF program invocation
//
// Preconditions:
// - TransactionContext must contain valid instruction stack
// - Current instruction context must be properly set up
// - All required accounts must be available and properly borrowed
//
// Postconditions:
// - Executes instruction through native program or SBPF virtual machine
// - Enforces compute budget limits and resource consumption
// - Handles program logging and debug information
// - Critical for secure and controlled program execution
//
// State Changes:
// - Executes program which may modify accounts and system state
// - Updates compute meter and instruction stack
// === END ANALYSIS ===
func (execCtx *ExecutionCtx) ExecuteInstruction() error {
	start := time.Now()
	//mlog.Log.Debugf("ExecuteInstruction")

	txCtx := execCtx.TransactionContext
	instrCtx, err := txCtx.CurrentInstructionCtx()
	if err != nil {
		return err
	}

	borrowedRootAccount, err := instrCtx.BorrowProgramAccount(txCtx, 0)
	if err != nil {
		//mlog.Log.Debugf("BorrowProgramAccount failed: %s", err)
		return InstrErrUnsupportedProgramId
	}

	//mlog.Log.Debugf("ExecuteInstruction, account: %s, owner: %s\n", borrowedRootAccount.Key(), borrowedRootAccount.Owner())

	ownerId := borrowedRootAccount.Owner()
	borrowedRootAccount.Drop()

	var builtinId solana.PublicKey
	if ownerId == a.NativeLoaderAddr {
		builtinId = borrowedRootAccount.Key()
	} else {
		//mlog.Log.Debugf("invoking bpf program")
		builtinId = ownerId
	}

	//mlog.Log.Debugf("resolving native program (%s)", builtinId)
	nativeProgramFn, nativeProgramStr, err := resolveNativeProgramById(builtinId)
	if err != nil { // unrecognised builtin
		return err
	}
	metrics.GlobalBlockReplay.ExecIxResolveNativeProgram.AddTimingSince(start)

	//mlog.Log.Debugf("calling native program %s", builtinId)
	start = time.Now()
	err = nativeProgramFn(execCtx)
	switch nativeProgramStr {
	case a.SystemProgramAddrStr:
		metrics.GlobalBlockReplay.ExecIxNativeProgramSystem.AddTimingSince(start)
	case a.StakeProgramAddrStr:
		metrics.GlobalBlockReplay.ExecIxNativeProgramStake.AddTimingSince(start)
	case a.VoteProgramAddrStr:
		metrics.GlobalBlockReplay.ExecIxNativeProgramVote.AddTimingSince(start)
	case a.ComputeBudgetProgramAddrStr:
		metrics.GlobalBlockReplay.ExecIxNativeProgramComputeBudget.AddTimingSince(start)
	case a.BpfLoader2AddrStr:
		metrics.GlobalBlockReplay.ExecIxNativeProgramBpfLoader2.AddTimingSince(start)
	case a.BpfLoaderDeprecatedAddrStr:
		metrics.GlobalBlockReplay.ExecIxNativeProgramBpfLoaderDeprecated.AddTimingSince(start)
	case a.BpfLoaderUpgradeableAddrStr:
		metrics.GlobalBlockReplay.ExecIxNativeProgramBpfLoaderUpgradeable.AddTimingSince(start)
	case a.ZkElgamalProofProgramAddrStr:
		metrics.GlobalBlockReplay.ExecIxNativeProgramZkElgamalProof.AddTimingSince(start)
	case a.Ed25519PrecompileAddrStr:
		metrics.GlobalBlockReplay.ExecIxNativeProgramEd25519Precompile.AddTimingSince(start)
	case a.Secp256kPrecompileAddrStr:
		metrics.GlobalBlockReplay.ExecIxNativeProgramSecp256kPrecompile.AddTimingSince(start)
	}

	return err
}

func (execCtx *ExecutionCtx) Push() error {
	txCtx := execCtx.TransactionContext

	idx := txCtx.InstructionTraceLength()
	instrCtx, err := txCtx.InstructionCtxAtIndexInTrace(idx)
	if err != nil {
		return err
	}

	programId, err := instrCtx.LastProgramKey(txCtx)
	if err != nil {
		return InstrErrUnsupportedProgramId
	}

	if txCtx.InstructionCtxStackHeight() != 0 {
		var contains bool
		for level := uint64(0); level < txCtx.InstructionCtxStackHeight(); level++ {
			ic, err := txCtx.InstructionCtxAtNestingLevel(level)
			if err == nil {
				programAcct, err := ic.BorrowLastProgramAccount(txCtx)
				if err == nil {
					programAcct.Drop()
					if programAcct.Key() == programId {
						contains = true
						break
					}
				}
			}
		}

		var isLast bool
		ic, err := txCtx.CurrentInstructionCtx()
		if err != nil {
			return err
		}
		programAcct, err := ic.BorrowLastProgramAccount(txCtx)
		if err == nil {
			if programAcct.Key() == programId {
				isLast = true
			}
			programAcct.Drop()
		}

		if contains && !isLast {
			return InstrErrReentrancyNotAllowed
		}
	}

	err = txCtx.Push()
	return err
}

func (execCtx *ExecutionCtx) Pop() error {
	return execCtx.TransactionContext.Pop()
}

func (execCtx *ExecutionCtx) StackHeight() uint64 {
	return execCtx.TransactionContext.InstructionCtxStackHeight()
}

func (execCtx *ExecutionCtx) NativeInvoke(instruction Instruction, signers []solana.PublicKey) error {
	//mlog.Log.Debugf("NativeInvoke")

	instrAccts, programIndices, err := execCtx.PrepareInstruction(instruction, signers)
	if err != nil {
		return err
	}

	err = execCtx.ProcessInstruction(instruction.Data, instrAccts, programIndices)
	return err
}

func (execCtx *ExecutionCtx) CheckAligned() bool {
	txCtx := execCtx.TransactionContext
	instrCtx, err := txCtx.CurrentInstructionCtx()
	if err != nil {
		return true
	}

	programAcct, err := instrCtx.BorrowLastProgramAccount(txCtx)
	if err != nil {
		return true
	}
	defer programAcct.Drop()

	if programAcct.Owner() == a.BpfLoaderDeprecatedAddr {
		return false
	} else {
		return true
	}
}

// === METHOD ANALYSIS ===
// Complexity Score: 3
// Risk Level: Medium
//
// Summary: Retrieves account state from current slot's account storage with thread-safe access
//
// Preconditions:
// - slotCtx must be properly initialized with valid Accounts storage
// - pubkey must be valid Solana public key
//
// Postconditions:
// - Returns cloned account data to prevent race conditions
// - Returns error if account not found or access fails
// - Safe for concurrent access due to cloning
//
// State Changes:
// - No state changes (read-only operation)
// === END ANALYSIS ===
func (slotCtx *SlotCtx) GetAccount(pubkey solana.PublicKey) (*accounts.Account, error) {
	pk := [32]byte(pubkey)
	acct, err := slotCtx.Accounts.GetAccount(&pk)
	if err != nil {
		return nil, err
	} else {
		return acct.Clone(), nil
	}
}

func (slotCtx *SlotCtx) GetParentAccount(pubkey solana.PublicKey) (*accounts.Account, error) {
	acct, err := slotCtx.ParentAccts.GetAccountWithoutLock(pubkey)
	if err != nil {
		return nil, err
	} else {
		return acct, nil
	}
}

func (slotCtx *SlotCtx) GetAccountFromAccountsDb(pubkey solana.PublicKey) (*accounts.Account, error) {
	acct, err := slotCtx.AccountsDb.GetAccount(slotCtx.Slot, pubkey)
	if err != nil {
		return nil, err
	} else {
		return acct, nil
	}
}

func (slotCtx *SlotCtx) SetAccount(pubkey solana.PublicKey, acct *accounts.Account) error {
	pk := [32]byte(pubkey)
	err := slotCtx.Accounts.SetAccount(&pk, acct)
	return err
}

func (slotCtx *SlotCtx) RecordModifiedAcct(pubkey solana.PublicKey) {
	slotCtx.AcctMapsMu.Lock()
	defer slotCtx.AcctMapsMu.Unlock()
	slotCtx.WritableAccts[pubkey] = true
	slotCtx.ModifiedAccts[pubkey] = true
}

func (slotCtx *SlotCtx) RecordWritableAcct(pubkey solana.PublicKey) {
	slotCtx.AcctMapsMu.Lock()
	defer slotCtx.AcctMapsMu.Unlock()
	slotCtx.WritableAccts[pubkey] = true
}
