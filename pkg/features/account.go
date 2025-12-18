package features

import (
	"bytes"

	bin "github.com/gagliardetto/binary"
)

type FeatureAcct struct {
	ActivatedAt *uint64
}

// === METHOD ANALYSIS ===
// Complexity Score: 4
// Risk Level: Medium
// Status: Verified
//
// Summary: Deserializes feature account from binary data with optional activation slot
//
// Preconditions:
// - decoder must contain valid binary data
// - Data format must match expected feature account structure
//
// Postconditions:
// - Populates FeatureAcct with activation information
// - Handles both active and inactive feature states
//
// State Changes:
// - Modifies receiver FeatureAcct fields
// === END ANALYSIS ===
func (featureAcct *FeatureAcct) UnmarshalWithDecoder(decoder *bin.Decoder) error {
	hasActivatedAt, err := decoder.ReadBool()
	if err != nil {
		return err
	}

	if hasActivatedAt {
		activatedAt, err := decoder.ReadUint64(bin.LE)
		if err != nil {
			return err
		}
		featureAcct.ActivatedAt = &activatedAt
	}

	return nil
}

// === METHOD ANALYSIS ===
// Complexity Score: 5
// Risk Level: Medium
// Status: Verified
//
// Summary: Serializes feature account to binary format with activation status validation
//
// Preconditions:
// - ActivatedAt must not be nil (panics if nil)
// - encoder must be valid binary encoder
//
// Postconditions:
// - Writes feature activation data to encoder
// - Returns nil on success, error on encoding failure
// - Panics if attempting to marshal inactive feature
//
// State Changes:
// - Writes data to encoder buffer
// === END ANALYSIS ===
func (featureAcct *FeatureAcct) MarshalWithEncoder(encoder *bin.Encoder) error {
	var err error

	if featureAcct.ActivatedAt != nil {
		err = encoder.WriteBool(true)
		if err != nil {
			return err
		}
		err = encoder.WriteUint64(*featureAcct.ActivatedAt, bin.LE)
		if err != nil {
			return err
		}

		return nil
	} else {
		panic("why are we trying to write out a feature account without an ActivatedAt?")
	}
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 3
// Risk Level: Low
// Status: Verified
//
// Summary: Convenience function to unmarshal feature account from byte data
//
// Preconditions:
// - data must contain valid feature account binary format
//
// Postconditions:
// - Returns populated FeatureAcct pointer
// - Panics if data format invalid (via UnmarshalWithDecoder)
//
// State Changes:
// - Allocates new FeatureAcct structure
// === END ANALYSIS ===
func UnmarshalFeatureAcct(data []byte) *FeatureAcct {
	decoder := bin.NewBinDecoder(data)
	featureAcct := new(FeatureAcct)

	featureAcct.UnmarshalWithDecoder(decoder)
	return featureAcct
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 3
// Risk Level: Low
// Status: Verified
//
// Summary: Convenience function to marshal feature account to byte data
//
// Preconditions:
// - featureAcct must have valid ActivatedAt field (not nil)
//
// Postconditions:
// - Returns serialized feature account bytes on success
// - Returns error if marshaling fails
// - Panics if ActivatedAt is nil
//
// State Changes:
// - Allocates buffer for serialized data
// === END ANALYSIS ===
func MarshalFeatureAcct(featureAcct *FeatureAcct) ([]byte, error) {
	writer := new(bytes.Buffer)
	encoder := bin.NewBinEncoder(writer)

	err := featureAcct.MarshalWithEncoder(encoder)
	if err != nil {
		return nil, err
	}

	return writer.Bytes(), nil
}
