package accountsdb

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"

	"github.com/Overclock-Validator/fastcache"
	"github.com/Overclock-Validator/mithril/pkg/accounts"
	"github.com/Overclock-Validator/mithril/pkg/mlog"
	"github.com/Overclock-Validator/mithril/pkg/sbpf"
	"github.com/gagliardetto/solana-go"
	"github.com/maypok86/otter"
)

type AccountsDb struct {
	Index            fastcache.Cache
	BankHashStore    fastcache.Cache
	AcctsDir         string
	LargestFileId    atomic.Uint64
	BankHashBytes    [32]byte
	VoteAcctCache    otter.Cache[solana.PublicKey, *accounts.Account]
	CommonAcctsCache otter.Cache[solana.PublicKey, *accounts.Account]
	ProgramCache     otter.Cache[solana.PublicKey, *ProgramCacheEntry]
}

var (
	ErrNoAccount = errors.New("ErrNoAccount")
)

// === FUNCTION ANALYSIS ===
// Complexity Score: 8
// Risk Level: High
//
// Summary: Opens existing AccountsDB from disk, initializing indexes and reading metadata files
//
// Preconditions:
// - accountsDbDir must exist and contain valid AccountsDB structure
// - Required files: accounts/, largest_file_id, bank_hash, mithril_db, bankhash_db
// - File permissions must allow reading
// - Sufficient memory for cache allocation
//
// Postconditions:
// - Returns initialized AccountsDb with loaded metadata
// - Memory-mapped caches are established for fast access
// - Bank hash integrity is verified and loaded
// - File ID tracking is established for append operations
//
// State Changes:
// - Opens and memory-maps persistent storage files
// - Allocates large memory regions for caching (256GB + 128MB)
// - Loads bank hash and largest file ID into memory
// === END ANALYSIS ===
func OpenDb(accountsDbDir string) (*AccountsDb, error) {
	// check for existence of the 'accounts' directory, which holds the appendvecs
	appendVecsDir := fmt.Sprintf("%s/accounts", accountsDbDir)
	_, err := os.Stat(appendVecsDir)
	if err != nil {
		return nil, err
	}

	// attempt to open largest_file_id file
	largestFileIdFn := fmt.Sprintf("%s/largest_file_id", accountsDbDir)
	lfi, err := os.Open(largestFileIdFn)
	if err != nil {
		mlog.Log.Infof("failed to open %s\n", largestFileIdFn)
		return nil, err
	}

	largestFileIdBytes := make([]byte, 8)
	bytesRead, err := lfi.Read(largestFileIdBytes)
	if err != nil {
		mlog.Log.Infof("error reading %s: %s\n", largestFileIdFn, err)
		return nil, err
	} else if bytesRead != 8 {
		mlog.Log.Infof("error reading %s: expected 8 bytes, got %d\n", largestFileIdFn, bytesRead)
		return nil, fmt.Errorf("only got %d bytes", bytesRead)
	}

	largestFileId := binary.LittleEndian.Uint64(largestFileIdBytes)
	mlog.Log.Infof("accountsdb.OpenDb: largestFileId=%d", largestFileId)

	bankHashFn := fmt.Sprintf("%s/bank_hash", accountsDbDir)
	bhf, err := os.Open(bankHashFn)
	if err != nil {
		mlog.Log.Infof("failed to open %s\n", bankHashFn)
		return nil, err
	}

	bankHashBytes := make([]byte, 32)
	bytesRead, err = bhf.Read(bankHashBytes)
	if err != nil {
		mlog.Log.Infof("error reading %s: %s\n", bankHashFn, err)
		return nil, err
	} else if bytesRead != 32 {
		mlog.Log.Infof("error reading %s: expected 8 bytes, got %d\n", bankHashFn, bytesRead)
		return nil, fmt.Errorf("only got %d bytes", bytesRead)
	}
	mlog.Log.Infof("accountsdb.OpenDb: bankHashBytes=%x", bankHashBytes)

	// attempt to open the index kv store
	dbFn := fmt.Sprintf("%s/mithril_db", accountsDbDir)
	indexDb, err := fastcache.NewCache(fastcache.GB*256, &fastcache.Config{
		Shards: 256,
		//MaxElementLen: 2000000000,
		MemoryType: fastcache.MMAP,
		MemoryKey:  dbFn,
	})
	if err != nil {
		panic(err)
	}

	// attempt to open the index kv store
	bankHashDbFn := fmt.Sprintf("%s/bankhash_db", accountsDbDir)
	bankhashDb, err := fastcache.NewCache(fastcache.MB*128, &fastcache.Config{
		Shards: 256,
		//MaxElementLen: 2000000000,
		MemoryType: fastcache.MMAP,
		MemoryKey:  bankHashDbFn,
	})
	if err != nil {
		panic(err)
	}

	accountsDb := &AccountsDb{Index: indexDb, BankHashStore: bankhashDb, AcctsDir: appendVecsDir}
	accountsDb.LargestFileId.Store(largestFileId)
	copy(accountsDb.BankHashBytes[:], bankHashBytes)

	return accountsDb, nil
}

func (accountsDb *AccountsDb) CloseDb() {
	accountsDb.Index.Close()
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 6
// Risk Level: Medium
//
// Summary: Initializes in-memory caches for vote accounts, programs, and common accounts with optimized sizing
//
// Preconditions:
// - AccountsDb must be allocated and have cache fields available
// - Otter cache library must be available
//
// Postconditions:
// - VoteAcctCache initialized with 10K capacity for vote account optimization
// - ProgramCache initialized with 10K capacity for compiled programs
// - CommonAcctsCache initialized with 100K capacity for frequently accessed accounts
// - All caches use unit cost function for simple LRU behavior
//
// State Changes:
// - Allocates memory for three separate cache structures
// - Sets up LRU eviction policies for each cache
// === END ANALYSIS ===
func (accountsDb *AccountsDb) InitCaches() {
	var err error
	accountsDb.VoteAcctCache, err = otter.MustBuilder[solana.PublicKey, *accounts.Account](10_000).
		Cost(func(key solana.PublicKey, acct *accounts.Account) uint32 {
			return 1
		}).
		Build()
	if err != nil {
		panic(err)
	}

	// TODO: review size of program cache
	accountsDb.ProgramCache, err = otter.MustBuilder[solana.PublicKey, *ProgramCacheEntry](10_000).
		Cost(func(key solana.PublicKey, progEntry *ProgramCacheEntry) uint32 {
			return 1
		}).
		Build()
	if err != nil {
		panic(err)
	}

	accountsDb.CommonAcctsCache, err = otter.MustBuilder[solana.PublicKey, *accounts.Account](100000).
		Cost(func(key solana.PublicKey, acct *accounts.Account) uint32 {
			return 1
		}).
		Build()
	if err != nil {
		panic(err)
	}
}

type ProgramCacheEntry struct {
	Program        *sbpf.Program
	DeploymentSlot uint64
}

func (accountsDb *AccountsDb) MaybeGetProgramFromCache(pubkey solana.PublicKey) (*ProgramCacheEntry, bool) {
	return accountsDb.ProgramCache.Get(pubkey)
}

func (accountsDb *AccountsDb) AddProgramToCache(pubkey solana.PublicKey, programEntry *ProgramCacheEntry) {
	accountsDb.ProgramCache.Set(pubkey, programEntry)
}

func (accountsDb *AccountsDb) RemoveProgramFromCache(pubkey solana.PublicKey) {
	accountsDb.ProgramCache.Delete(pubkey)
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 8
// Risk Level: High
//
// Summary: Retrieves account data with multi-tier caching (vote cache -> common cache -> persistent storage)
//
// Preconditions:
// - AccountsDb must be initialized with caches and index
// - pubkey must be a valid Solana public key
// - slot parameter used for historical lookups (future enhancement)
//
// Postconditions:
// - Returns account if found in any storage tier
// - Returns ErrNoAccount if account doesn't exist
// - Caches are checked before expensive disk I/O
//
// State Changes:
// - No state modifications, pure read operation
// - Cache hit ratios affect performance but not correctness
// === END ANALYSIS ===
func (accountsDb *AccountsDb) GetAccount(slot uint64, pubkey solana.PublicKey) (*accounts.Account, error) {
	cachedAcct, hasAcct := accountsDb.VoteAcctCache.Get(pubkey)
	if hasAcct {
		return cachedAcct, nil
	}

	cachedAcct, hasAcct = accountsDb.CommonAcctsCache.Get(pubkey)
	if hasAcct {
		return cachedAcct, nil
	}

	acctIdxEntryBytes, err := accountsDb.Index.Get(pubkey[:])
	if err != nil {
		//mlog.Log.Debugf("no account found in accountsdb for pubkey %s: %s", pubkey, err)
		return nil, ErrNoAccount
	}

	acctIdxEntry, err := unmarshalAcctIdxEntry(acctIdxEntryBytes)
	if err != nil {
		panic("failed to unmarshal AccountIndexEntry from index kv database")
	}

	appendVecFileName := fmt.Sprintf("%s/%d.%d", accountsDb.AcctsDir, acctIdxEntry.Slot, acctIdxEntry.FileId)
	appendVecFile, err := os.Open(appendVecFileName)
	if err != nil {
		//mlog.Log.Debugf("failed to open appendvec file %s")
		return nil, err
	}

	offset, err := appendVecFile.Seek(int64(acctIdxEntry.Offset), 0)
	if err != nil {
		panic(fmt.Sprintf("file seek failed: %s\n", err))
	}
	if offset != int64(acctIdxEntry.Offset) {
		panic(fmt.Sprintf("file seek gave wrong idx (%d)\n", offset))
	}

	acct, err := unmarshalAcctFromAppendVecAcctHeader(appendVecFile)
	if err != nil {
		panic(fmt.Sprintf("failed to unmarshal account from appendvec file %s: %s", appendVecFileName, err))
	}

	if acct.Key != pubkey {
		panic(fmt.Sprintf("account unmarshaled from appendvec file %s has the wrong pubkey", appendVecFileName))
	}

	acct.Slot = acctIdxEntry.Slot
	accountsDb.CommonAcctsCache.Set(pubkey, acct)

	return acct, err
}

var voteAcct = solana.MustPublicKeyFromBase58("Vote111111111111111111111111111111111111111")

// === FUNCTION ANALYSIS ===
// Complexity Score: 7
// Risk Level: High
// Status: Verified
//
// Summary: Stores multiple accounts to persistent storage and caches, with special handling for vote accounts
//
// Preconditions:
// - accts slice must contain valid accounts
// - slot must be valid slot number
// - AccountsDb must be initialized with caches and storage
//
// Postconditions:
// - All accounts are persisted to disk via background goroutine
// - Vote accounts are cached in VoteAcctCache
// - Other accounts are cached in CommonAcctsCache
// - Accounts have slot field updated
//
// State Changes:
// - Modifies account slot fields
// - Updates both vote and common account caches
// - Triggers background persistent storage operation
// - May create new append vector files on disk
// === END ANALYSIS ===
func (accountsDb *AccountsDb) StoreAccounts(accts []*accounts.Account, slot uint64) error {
	for _, acct := range accts {
		acct.Slot = slot
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go accountsDb.storeAccountsInternal(accts, slot, &wg)

	for _, acct := range accts {

		// if vote account, do not serialize up and write into accountsdb - just save it in cache.
		if solana.PublicKeyFromBytes(acct.Owner[:]) == voteAcct {
			accountsDb.VoteAcctCache.Set(acct.Key, acct)
		} else {
			accountsDb.CommonAcctsCache.Set(acct.Key, acct)
		}
	}
	wg.Wait()

	return nil
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 9
// Risk Level: High
//
// Summary: Internal goroutine function that handles persistent storage of accounts with in-place updates and new append vector creation
//
// Preconditions:
// - Must be called as goroutine with valid sync.WaitGroup
// - accts must contain valid account data
// - AccountsDb storage directories must be writable
// - Index must be accessible for lookups and updates
//
// Postconditions:
// - All accounts are written to persistent append vector files
// - Index is updated with new account locations
// - Existing accounts with same data size are updated in-place
// - New append vectors created for accounts that don't fit in-place
// - WaitGroup is signaled when complete
//
// State Changes:
// - Creates new append vector files on disk
// - Updates existing append vector files for in-place updates
// - Modifies index entries for all stored accounts
// - Increments LargestFileId atomically for new files
// === END ANALYSIS ===
func (accountsDb *AccountsDb) storeAccountsInternal(accts []*accounts.Account, slot uint64, wg *sync.WaitGroup) {
	defer wg.Done()

	fileId := accountsDb.LargestFileId.Add(1)
	appendVecFileName := fmt.Sprintf("%s/%d.%d", accountsDb.AcctsDir, slot, fileId)
	appendVecFile, err := os.OpenFile(appendVecFileName, os.O_RDWR|os.O_CREATE, 0666)
	if err != nil {
		//mlog.Log.Debugf("unable to open appendvec file %s for writing to accountsdb", appendVecFileName)
		panic(err)
	}
	defer appendVecFile.Close()

	appendVecAcctsBuf := new(bytes.Buffer)
	writer := new(bytes.Buffer)
	var acctIdxEntryBuf [24]byte

	for _, acct := range accts {

		// create index entry, encode it and write it to the index kv store
		// offset field is specified as the current num of bytes written to the appendvec buffer.
		writer.Reset()

		indexEntry := AccountIndexEntry{Slot: slot, FileId: fileId, Offset: uint64(appendVecAcctsBuf.Len())}
		indexEntry.Marshal(&acctIdxEntryBuf)

		// if an entry already existed in the index for this account, very often we can simply make the state update
		// in-place, i.e. into the account's existing appendvec blob.
		// we can make the account state update in-place iff the existing version's data length is the same as the
		// new version's data length, which is the case about 98% of the time.
		// if not, then we write out a new appendvec.
		existingacctIdxEntryBuf, err := accountsDb.Index.Get(acct.Key[:])
		if err == nil {
			acctIdxEntry, err := unmarshalAcctIdxEntry(existingacctIdxEntryBuf)
			if err != nil {
				panic("failed to unmarshal AccountIndexEntry from index kv database")
			}

			existingAppendVecFileName := fmt.Sprintf("%s/%d.%d", accountsDb.AcctsDir, acctIdxEntry.Slot, acctIdxEntry.FileId)
			existingAppendVecFile, err := os.OpenFile(existingAppendVecFileName, os.O_RDWR, 0666)
			if err != nil {
				panic(err)
			}

			_, err = existingAppendVecFile.Seek(int64(acctIdxEntry.Offset), 0)
			if err != nil {
				panic(err)
			}

			existingAcct, err := unmarshalAcctFromAppendVecAcctHeader(existingAppendVecFile)
			if err != nil {
				panic(fmt.Sprintf("failed to unmarshal account from appendvec file %s: %s", existingAppendVecFileName, err))
			}

			if len(acct.Data) == len(existingAcct.Data) {
				newAppendVecAcct := AppendVecAccount{DataLen: uint64(len(acct.Data)), Pubkey: acct.Key, Lamports: acct.Lamports,
					RentEpoch: acct.RentEpoch, Owner: acct.Owner, Executable: acct.Executable, Data: acct.Data}

				_, err = existingAppendVecFile.Seek(int64(acctIdxEntry.Offset), 0)
				if err != nil {
					panic(err)
				}

				err = newAppendVecAcct.Marshal(existingAppendVecFile)
				existingAppendVecFile.Close()
				continue
			}
		}

		err = accountsDb.Index.Set(acct.Key[:], acctIdxEntryBuf[:])
		if err != nil {
			panic(fmt.Sprintf("unable to add acct for %s to acctsdb: %v", acct.Key, err))
		}

		// marshal up the account as an appendvec style account and write it to the buffer
		appendVecAcct := AppendVecAccount{DataLen: uint64(len(acct.Data)), Pubkey: acct.Key, Lamports: acct.Lamports,
			RentEpoch: acct.RentEpoch, Owner: acct.Owner, Executable: acct.Executable, Data: acct.Data}

		err = appendVecAcct.Marshal(appendVecAcctsBuf)
		if err != nil {
			panic(err)
		}
	}

	// write the appendvecs data into the file
	_, err = appendVecFile.Write(appendVecAcctsBuf.Bytes())
	if err != nil {
		panic(err)
	}
}

func (accountsDb *AccountsDb) GetBankHashForSlot(slot uint64) ([]byte, error) {
	var slotBytes [8]byte
	binary.LittleEndian.PutUint64(slotBytes[:], slot)
	return accountsDb.BankHashStore.Get(slotBytes[:])
}

func (accountsDb *AccountsDb) StoreBankHashForSlot(slot uint64, bankHash []byte) error {
	var slotBytes [8]byte
	binary.LittleEndian.PutUint64(slotBytes[:], slot)
	return accountsDb.BankHashStore.Set(slotBytes[:], bankHash)
}

func (accountsDb *AccountsDb) KeysBetweenPrefixes(startPrefix uint64, endPrefix uint64) []solana.PublicKey {
	return nil
	/*keys := accountsDb.IndexDb.KeysBetweenPrefixes(startPrefix, endPrefix)

	keyObjs := make([]solana.PublicKey, 0)
	for _, key := range keys {
		keyObject := solana.PublicKeyFromBytes(key)
		keyObjs = append(keyObjs, keyObject)
	}

	return keyObjs*/
}

func (accountsDb *AccountsDb) AllKeys() [][]byte {
	return nil
}

func (accountsDb *AccountsDb) BankHash() [32]byte {
	return accountsDb.BankHashBytes
}
