package accountsdb

import (
	"encoding/binary"
	"fmt"

	"github.com/gagliardetto/solana-go"
)

// === STRUCT ANALYSIS ===
// Complexity Score: 4
// Risk Level: Medium
//
// Summary: Index entry containing location information for accounts in append vector files
//
// Preconditions:
// - Slot must be valid blockchain slot number
// - FileId must correspond to existing append vector file
// - Offset must be valid position within file bounds
//
// Postconditions:
// - Provides efficient account location lookup
// - Enables O(1) account retrieval from storage
// - Supports binary serialization for persistence
//
// State Changes:
// - No direct state changes (data structure)
// === END ANALYSIS ===
type AccountIndexEntry struct {
	Slot   uint64
	FileId uint64
	Offset uint64
}

func (entry AccountIndexEntry) Marshal(out *[24]byte) {
	binary.LittleEndian.PutUint64(out[0:8], entry.Slot)
	binary.LittleEndian.PutUint64(out[8:16], entry.FileId)
	binary.LittleEndian.PutUint64(out[16:24], entry.Offset)
}

func (entry *AccountIndexEntry) Unmarshal(in *[24]byte) {
	entry.Slot = binary.LittleEndian.Uint64(in[0:8])
	entry.FileId = binary.LittleEndian.Uint64(in[8:16])
	entry.Offset = binary.LittleEndian.Uint64(in[16:24])
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 4
// Risk Level: Medium
//
// Summary: Safely unmarshals AccountIndexEntry with length validation
//
// Preconditions:
// - data must contain at least 24 bytes
// - Data must be in correct binary format
//
// Postconditions:
// - Returns populated AccountIndexEntry on success
// - Returns error if data too short or malformed
//
// State Changes:
// - Allocates new AccountIndexEntry structure
// === END ANALYSIS ===
func unmarshalAcctIdxEntry(data []byte) (*AccountIndexEntry, error) {
	if len(data) < 24 {
		return nil, fmt.Errorf("unmarshalAcctIdxEntry: input had %d < 24 minimum bytes", len(data))
	}
	out := &AccountIndexEntry{}
	out.Unmarshal((*[24]byte)(data[:24]))
	return out, nil
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 7
// Risk Level: Medium
//
// Summary: Builds complete index from append vector data by parsing all account entries
//
// Preconditions:
// - data must contain valid append vector file content
// - fileSize must accurately reflect data length
// - slot and fileId must be valid metadata
//
// Postconditions:
// - Returns parallel slices of public keys and index entries
// - Processes entire append vector file sequentially
// - Pre-allocates for efficiency (20000 accounts)
//
// State Changes:
// - Allocates memory for public keys and index entries
// - No modifications to input data
// === END ANALYSIS ===
func BuildIndexEntriesFromAppendVecs(data []byte, fileSize uint64, slot uint64, fileId uint64) ([]solana.PublicKey, []AccountIndexEntry, error) {
	pubkeys := make([]solana.PublicKey, 0, 20000)
	acctIdxEntries := make([]AccountIndexEntry, 0, 20000)
	var err error

	parser := &appendVecParser{Buf: data, FileSize: fileSize, FileId: fileId, Slot: slot}

	for {
		pubkeys = append(pubkeys, solana.PublicKey{})
		acctIdxEntries = append(acctIdxEntries, AccountIndexEntry{})
		err = parser.ParseNextAcct(&pubkeys[len(pubkeys)-1], &acctIdxEntries[len(acctIdxEntries)-1])
		if err != nil {
			break
		}
	}

	return pubkeys, acctIdxEntries, nil
}
