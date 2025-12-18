package snapshot

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"io/ioutil"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Overclock-Validator/mithril/pkg/accountsdb"
	"github.com/Overclock-Validator/mithril/pkg/mlog"
	bin "github.com/gagliardetto/binary"
	"github.com/gagliardetto/solana-go"
	"github.com/klauspost/compress/zstd"
	"github.com/pierrec/lz4/v4"
)

// === FUNCTION ANALYSIS ===
// Complexity Score: 9
// Risk Level: High
//
// Summary: Extracts and unmarshals snapshot manifest from compressed archive while setting up accounts directory
//
// Preconditions:
// - filename must point to valid snapshot archive (tar.zst or similar)
// - accountsDbDir must be writable for directory creation
// - Archive must contain valid manifest in snapshots/SLOT/SLOT structure
// - Sufficient disk space for extraction
//
// Postconditions:
// - Returns populated SnapshotManifest and open file handle
// - Creates accountsDbDir with proper permissions (0775)
// - Extracts manifest file to accountsDbDir/manifest
// - File handle remains open for subsequent processing
//
// State Changes:
// - Creates directory structure on filesystem
// - Writes manifest file to disk
// - Opens file handle (caller must close)
// === END ANALYSIS ===
func UnmarshalManifestFromSnapshot(filename string, accountsDbDir string) (*SnapshotManifest, *os.File, error) {
	manifest := new(SnapshotManifest)

	file, err := os.Open(filename)
	if err != nil {
		return nil, nil, err
	}

	if err = os.MkdirAll(accountsDbDir, 0775); err != nil {
		return nil, nil, err
	}
	tarReader, err := newSnapshotReader(file)
	if err != nil {
		panic(err)
	}

	writer := new(bytes.Buffer)

	for {
		header, err := tarReader.Next()
		if err != nil {
			return nil, nil, err
		}

		// identify manifest file, whose path is of the form "snapshots/SLOT/SLOT"
		if strings.Contains(header.Name, "snapshots/") {
			if strings.Count(header.Name, "/") == 2 {
				_, err := io.Copy(writer, tarReader)
				if err != nil {
					return nil, nil, err
				}
				err = os.WriteFile(filepath.Join(accountsDbDir, "manifest"), writer.Bytes(), 0644)
				if err != nil {
					mlog.Log.Errorf("err copying manifest file out: %s\n", err)
					return nil, nil, err
				}
				break
			}
		}
	}

	decoder := bin.NewBinDecoder(writer.Bytes())
	err = manifest.UnmarshalWithDecoder(decoder)

	return manifest, file, err
}

type appendVecCopyingTask struct {
	Filename                string
	TarBuffer               *bytes.Buffer
	FromIncrementalSnapshot bool
}

type indexEntryBuilderTask struct {
	Data     []byte
	FileSize uint64
	Slot     uint64
	FileId   uint64
}

type indexEntryCommitterTask struct {
	IndexEntries []accountsdb.AccountIndexEntry
	Pubkeys      []solana.PublicKey
}

const (
	snapshotTypeZst = iota
	snapshotTypeLz4
)

var (
	ZstdDecoderConcurrency = runtime.NumCPU()
)

// === FUNCTION ANALYSIS ===
// Complexity Score: 4
// Risk Level: Medium
//
// Summary: Creates appropriate decompression reader based on snapshot compression type
//
// Preconditions:
// - snapshotType must be valid (snapshotTypeZst or snapshotTypeLz4)
// - file must be open readable file handle
//
// Postconditions:
// - Returns configured decompression reader for the format
// - Uses buffered monitoring reader for performance tracking
// - Configures optimal concurrency for Zstandard decompression
//
// State Changes:
// - Creates new reader instances with appropriate decompression
// === END ANALYSIS ===
func readerForCompressionType(snapshotType int, file *os.File) (io.Reader, error) {
	var reader io.Reader

	bmr, err := NewBufMonReader(file)
	if err != nil {
		return nil, err
	}
	if snapshotType == snapshotTypeZst {
		zstdReader, err := zstd.NewReader(bmr, zstd.WithDecoderConcurrency(ZstdDecoderConcurrency))
		if err != nil {
			return nil, err
		}
		reader = zstdReader
	} else if snapshotType == snapshotTypeLz4 {
		reader = lz4.NewReader(bmr)
	} else {
		panic("unknown snapshot type")
	}

	return reader, nil
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 2
// Risk Level: Low
//
// Summary: Determines snapshot compression type from file extension
//
// Preconditions:
// - snapshotFileName must be valid filename with extension
//
// Postconditions:
// - Returns snapshotTypeZst for .zst files
// - Returns snapshotTypeLz4 for .lz4 files
// - Panics for unsupported file extensions
//
// State Changes:
// - No state changes (pure function)
// === END ANALYSIS ===
func parseSnapshotType(snapshotFileName string) int {
	var snapshotType int
	fileExt := filepath.Ext(snapshotFileName)

	if fileExt == ".zst" {
		snapshotType = snapshotTypeZst
	} else if fileExt == ".lz4" {
		snapshotType = snapshotTypeLz4
	} else {
		panic(fmt.Sprintf("unknown snapshot compression type - file ext: %s", fileExt))
	}

	return snapshotType
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 4
// Risk Level: Medium
//
// Summary: Creates tar reader with appropriate decompression for snapshot file
//
// Preconditions:
// - snapshotFile must be open readable snapshot file
// - File must be valid compressed tar archive
//
// Postconditions:
// - Returns tar.Reader configured with proper decompression
// - Seeks file to start before creating reader
// - Enables sequential processing of tar archive entries
//
// State Changes:
// - Seeks file to beginning position
// - Creates new reader instances for decompression chain
// === END ANALYSIS ===
func newSnapshotReader(snapshotFile *os.File) (*tar.Reader, error) {
	snapshotFile.Seek(0, io.SeekStart)
	snapshotType := parseSnapshotType(snapshotFile.Name())
	reader, err := readerForCompressionType(snapshotType, snapshotFile)
	if err != nil {
		return nil, err
	}
	return tar.NewReader(reader), nil
}

// === FUNCTION ANALYSIS ===
// Complexity Score: 4
// Risk Level: Medium
//
// Summary: Loads and deserializes snapshot manifest from standalone file
//
// Preconditions:
// - filename must point to valid manifest file
// - File must contain binary-encoded snapshot manifest
//
// Postconditions:
// - Returns fully deserialized SnapshotManifest structure
// - Returns error if file cannot be read or decoded
// - Enables loading manifest without processing full snapshot
//
// State Changes:
// - Opens and reads manifest file
// - Creates new SnapshotManifest instance
// === END ANALYSIS ===
func LoadManifestFromFile(filename string) (*SnapshotManifest, error) {
	manifestFile, err := os.Open(filename)
	if err != nil {
		mlog.Log.Errorf("failed to open %s\n", filename)
		return nil, err
	}
	manifestBytes, err := ioutil.ReadAll(manifestFile)
	if err != nil {
		return nil, err
	}

	manifest := new(SnapshotManifest)
	decoder := bin.NewBinDecoder(manifestBytes)
	err = manifest.UnmarshalWithDecoder(decoder)
	if err != nil {
		return nil, err
	}

	return manifest, nil
}
