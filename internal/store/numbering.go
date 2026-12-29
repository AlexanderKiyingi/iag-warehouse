package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Document numbering.
//
// Count sheets, gate passes and handover slips are documents people quote at
// each other — over a radio, in a security ledger, on a phone call to the mill —
// so they need short readable numbers rather than UUIDs. The counter row is
// locked for the life of the caller's transaction, which means a number is only
// consumed if the document that claimed it is actually committed: an abandoned
// draft leaves no gap, and a gap in a gate-pass series is exactly the kind of
// thing that has to be explained to an auditor.
//
// The scope key carries the year, so each series restarts at 1 each January and
// the year in the number is the year in the sequence.
func nextDocumentNumber(ctx context.Context, tx pgx.Tx, series, prefix string) (string, error) {
	year := time.Now().UTC().Year()
	scope := fmt.Sprintf("%s:%d", series, year)

	var n int64
	err := tx.QueryRow(ctx, `
		INSERT INTO wh_document_counters (scope, next_value)
		VALUES ($1, 2)
		ON CONFLICT (scope) DO UPDATE SET
			next_value = wh_document_counters.next_value + 1,
			updated_at = NOW()
		RETURNING next_value - 1`, scope).Scan(&n)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%d-%06d", prefix, year, n), nil
}

// gatePassSeries is the one counter behind every GP- number. The slip workflow
// and the flat /gate-passes API each had their own while writing to the same
// unique wh_slips.slip_no, so the second to reach a number was refused, its
// counter rolled back with it, and it asked for the same number for ever.
const gatePassSeries = "gatepass"

// nextFreeDocumentNumber is nextDocumentNumber for a series people can also type
// into: it passes over numbers already in use. takenSQL answers whether $1 is
// taken. The counter row stays locked, so no other automatic number can be
// given out between the check and the insert.
func nextFreeDocumentNumber(ctx context.Context, tx pgx.Tx, series, prefix, takenSQL string) (string, error) {
	for {
		no, err := nextDocumentNumber(ctx, tx, series, prefix)
		if err != nil {
			return "", err
		}
		var taken bool
		if err := tx.QueryRow(ctx, takenSQL, no).Scan(&taken); err != nil {
			return "", err
		}
		if !taken {
			return no, nil
		}
	}
}

const (
	slipNoTaken = `SELECT EXISTS (SELECT 1 FROM wh_slips WHERE slip_no = $1)`
	lpnTaken    = `SELECT EXISTS (SELECT 1 FROM wh_handling_units WHERE lpn = $1)`
)
