package accountsdb

import (
	"context"
	"math"
	"sync"

	"github.com/Overclock-Validator/mithril/pkg/accounts"
	"github.com/gagliardetto/solana-go"
)

var systemProgramAddr [32]byte

// === METHOD ANALYSIS ===
// Complexity Score: 8
// Risk Level: High
//
// Summary: Parallel batch account retrieval with bounded concurrency and context cancellation support
//
// Preconditions:
// - db must be properly initialized AccountsDb
// - slot must be valid blockchain slot number
// - pks must contain valid public keys
// - ctx should handle cancellation properly
//
// Postconditions:
// - Returns accounts array matching input public keys order
// - Creates default accounts for non-existent keys
// - Cancellable via context for long-running operations
// - Uses bounded semaphore to limit concurrent I/O
//
// State Changes:
// - No direct database modifications (read-only)
// - May cache accessed accounts depending on implementation
// === END ANALYSIS ===
func (db *AccountsDb) GetAccountsBatch(ctx context.Context, slot uint64, pks []solana.PublicKey) ([]*accounts.Account, error) {
	n := len(pks)
	if n == 0 {
		return nil, nil
	}
	out := make([]*accounts.Account, n)

	// Use a bounded semaphore so we don’t spawn unbounded I/O.
	maxWorkers := 128 //runtime.NumCPU() * 2
	sem := make(chan struct{}, maxWorkers)

	// Fan‑out jobs.
	var wg sync.WaitGroup
	errCh := make(chan error, 1)

	for i, pk := range pks {
		wg.Add(1)
		go func(idx int, key solana.PublicKey) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			// Early exit if the context has been cancelled.
			select {
			case <-ctx.Done():
				return
			default:
			}

			acct, err := db.GetAccount(slot, key)
			if err != nil && err != ErrNoAccount {
				select {
				case errCh <- err:
				default:
				}
				return
			}
			if err == ErrNoAccount || (acct != nil && acct.Lamports == 0) {
				acct = &accounts.Account{Key: pk, Owner: systemProgramAddr, RentEpoch: math.MaxUint64}
			}
			out[idx] = acct
		}(i, pk)
	}

	// Wait and propagate first non‑nil error.
	go func() {
		wg.Wait()
		close(errCh)
	}()

	if err, ok := <-errCh; ok && err != nil {
		return nil, err
	}
	return out, nil
}
