package accountsdb

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/Overclock-Validator/mithril/pkg/accounts"
	"github.com/Overclock-Validator/mithril/pkg/util"
	"github.com/gagliardetto/solana-go"
)

// === STRUCT ANALYSIS ===
// Complexity Score: 6
// Risk Level: High
//
// Summary: Account data structure for append vector storage format with complete account state
//
// Preconditions:
// - All fields must contain valid account data
// - Data length must match actual Data slice length
// - Hash must be valid for account integrity verification
//
// Postconditions:
// - Provides complete account representation for storage
// - Supports serialization to/from append vector format
// - Enables account integrity verification via hash
//
// State Changes:
// - No direct state changes (data structure)
// === END ANALYSIS ===
type AppendVecAccount struct {
	WriteVersion uint64
	DataLen      uint64
	Pubkey       solana.PublicKey
	Lamports     uint64
	RentEpoch    uint64
	Owner        solana.PublicKey
	Executable   bool
	Padding      [7]byte
	Hash         [32]byte
	Data         []byte
}

const (
	hdrLen        = 136
	dataLenOffset = 8
	pubkeyOffset  = 16
)

type appendVecParser struct {
	Buf      []byte
	FileSize uint64
	Offset   uint64

	FileId uint64
	Slot   uint64
}

// === METHOD ANALYSIS ===
// Complexity Score: 6
// Risk Level: Medium
//
// Summary: Parses next account entry from append vector buffer without loading full account data
//
// Preconditions:
// - Parser must be properly initialized with valid buffer
// - Sufficient bytes must remain for complete account header
// - Buffer bounds must be respected to prevent overflow
//
// Postconditions:
// - Returns parsed public key and index entry
// - Advances parser offset for next account
// - Returns error on buffer overflow or corruption
//
// State Changes:
// - Updates parser Offset to next account position
// - Modifies pk and a parameters with parsed data
// === END ANALYSIS ===
func (parser *appendVecParser) ParseNextAcct(pk *solana.PublicKey, a *AccountIndexEntry) error {
	if parser.Offset+hdrLen > parser.FileSize {
		return fmt.Errorf("overflow")
	}

	dataLen := binary.LittleEndian.Uint64(parser.Buf[parser.Offset+dataLenOffset : parser.Offset+dataLenOffset+8])

	*pk = solana.PublicKeyFromBytes(parser.Buf[parser.Offset+pubkeyOffset : parser.Offset+pubkeyOffset+32])
	a.Slot = parser.Slot
	a.FileId = parser.FileId
	a.Offset = parser.Offset

	parser.Offset += hdrLen

	if parser.Offset+dataLen > parser.FileSize {
		return fmt.Errorf("overflow")
	}

	parser.Offset += util.AlignUp(dataLen, 8)

	return nil
}

// === METHOD ANALYSIS ===
// Complexity Score: 5
// Risk Level: Medium
//
// Summary: Deserializes complete AppendVecAccount from binary reader using little-endian format
//
// Preconditions:
// - buf must contain complete append vector account data
// - Header must be exactly hdrLen (136) bytes
// - Data section must match DataLen field
//
// Postconditions:
// - Populates all account fields from binary data
// - Allocates and reads account data section
// - Returns error on read failures or format issues
//
// State Changes:
// - Modifies all fields of receiver AppendVecAccount
// - Allocates memory for Data field
// === END ANALYSIS ===
func (acct *AppendVecAccount) Unmarshal(buf io.Reader) error {
	var err error
	var hdrBytes [hdrLen]byte
	_, err = buf.Read(hdrBytes[:])
	if err != nil {
		return err
	}

	acct.WriteVersion = binary.LittleEndian.Uint64(hdrBytes[:8])
	acct.DataLen = binary.LittleEndian.Uint64(hdrBytes[8:16])
	copy(acct.Pubkey[:], hdrBytes[16:48])
	acct.Lamports = binary.LittleEndian.Uint64(hdrBytes[48:56])
	acct.RentEpoch = binary.LittleEndian.Uint64(hdrBytes[56:64])
	copy(acct.Owner[:], hdrBytes[64:96])
	acct.Executable = hdrBytes[96] != 0
	copy(acct.Padding[:], hdrBytes[97:104])
	copy(acct.Hash[:], hdrBytes[104:136])

	acct.Data = make([]byte, acct.DataLen)
	_, err = buf.Read(acct.Data)

	return err
}

var padding [2048]byte

// === METHOD ANALYSIS ===
// Complexity Score: 6
// Risk Level: Medium
//
// Summary: Serializes AppendVecAccount to binary writer with proper alignment and padding
//
// Preconditions:
// - Account fields must be properly initialized
// - buf must be writable and have sufficient capacity
// - DataLen must accurately reflect Data slice length
//
// Postconditions:
// - Writes complete account data in append vector format
// - Applies proper 8-byte alignment padding
// - Returns error on write failures
//
// State Changes:
// - Writes data to provided buffer/writer
// - No changes to receiver account
// === END ANALYSIS ===
func (acct *AppendVecAccount) Marshal(buf io.Writer) error {
	var err error
	var hdrBytes [hdrLen]byte

	binary.LittleEndian.PutUint64(hdrBytes[:8], acct.WriteVersion)
	binary.LittleEndian.PutUint64(hdrBytes[8:16], acct.DataLen)
	copy(hdrBytes[16:48], acct.Pubkey[:])
	binary.LittleEndian.PutUint64(hdrBytes[48:56], acct.Lamports)
	binary.LittleEndian.PutUint64(hdrBytes[56:64], acct.RentEpoch)
	copy(hdrBytes[64:96], acct.Owner[:])

	if acct.Executable {
		hdrBytes[96] = 1
	} else {
		hdrBytes[96] = 0
	}

	copy(hdrBytes[97:104], acct.Padding[:])
	copy(hdrBytes[104:136], acct.Hash[:])

	_, err = buf.Write(hdrBytes[:])
	if err != nil {
		return err
	}

	_, err = buf.Write(acct.Data)
	if err != nil {
		return err
	}

	numPaddingBytes := util.AlignUp(acct.DataLen, 8) - acct.DataLen
	n, err := buf.Write(padding[:numPaddingBytes])
	if err != nil {
		return err
	} else if n != int(numPaddingBytes) {
		return fmt.Errorf("number of padding bytes written was %d rather than %d", n, numPaddingBytes)
	}

	return nil
}

func (appendVecAcct *AppendVecAccount) ToAccount() *accounts.Account {
	acct := &accounts.Account{Key: appendVecAcct.Pubkey, Lamports: appendVecAcct.Lamports,
		RentEpoch: appendVecAcct.RentEpoch, Owner: appendVecAcct.Owner, Executable: appendVecAcct.Executable,
		Data: appendVecAcct.Data}

	return acct
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 4
// Risk Level: Medium
//
// Summary: Convenience function to unmarshal and convert append vector account in one operation
//
// Preconditions:
// - buf must contain valid append vector account data
// - Reader must be positioned at account header start
//
// Postconditions:
// - Returns standard accounts.Account on success
// - Returns nil and error on unmarshaling failure
// - Combines unmarshaling and conversion operations
//
// State Changes:
// - Advances reader position by account size
// - Allocates new account structure
// === END ANALYSIS ===
func unmarshalAcctFromAppendVecAcctHeader(buf io.Reader) (*accounts.Account, error) {
	var appendVecAcct AppendVecAccount
	err := appendVecAcct.Unmarshal(buf)
	if err != nil {
		return nil, err
	}

	return appendVecAcct.ToAccount(), nil
}
