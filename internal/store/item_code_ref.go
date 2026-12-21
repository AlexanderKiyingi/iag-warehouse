package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Stock thresholds and returns identify their item by CODE (wh_items.sku,
// migration 051). Callers may still send only a name; it is resolved to a code
// when exactly one item carries it, and otherwise the row keeps the name alone
// (item_code NULL) until someone names the code.

func nullIfEmpty(v string) any {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return strings.TrimSpace(v)
}

// itemByCode finds the item whose code is code (case-insensitive).
func itemByCode(ctx context.Context, q deptQuerier, code string) (sku, name string, found bool, err error) {
	err = q.QueryRow(ctx, `SELECT sku, name FROM wh_items WHERE lower(btrim(sku)) = lower(btrim($1)) AND btrim(sku) <> ''`, code).Scan(&sku, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	return sku, name, err == nil, err
}

// itemByText resolves free text to an item code: the text is the code, else the
// item's name when exactly one item carries it.
func itemByText(ctx context.Context, q deptQuerier, text string) (sku, name string, found bool, err error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", "", false, nil
	}
	if sku, name, found, err = itemByCode(ctx, q, text); err != nil || found {
		return
	}
	rows, err := q.Query(ctx, `SELECT sku, name FROM wh_items WHERE lower(btrim(name)) = lower($1) LIMIT 2`, text)
	if err != nil {
		return "", "", false, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
		if err = rows.Scan(&sku, &name); err != nil {
			return "", "", false, err
		}
	}
	if err = rows.Err(); err != nil {
		return "", "", false, err
	}
	if n != 1 || strings.TrimSpace(sku) == "" {
		return "", "", false, nil
	}
	return sku, name, true, nil
}

// resolveItemRef settles the (code, name) a new row is stored with. A code must
// exist; the stored name is then the item's own name unless the caller gave one.
func resolveItemRef(ctx context.Context, q deptQuerier, code, name string) (string, string, error) {
	code, name = strings.TrimSpace(code), strings.TrimSpace(name)
	if code != "" {
		sku, iname, found, err := itemByCode(ctx, q, code)
		if err != nil {
			return "", "", err
		}
		if !found {
			return "", "", fmt.Errorf("%w: no item has the code %q", ErrInvalidArgument, code)
		}
		if name == "" {
			name = iname
		}
		return sku, name, nil
	}
	if name == "" {
		return "", "", fmt.Errorf("%w: item is required", ErrInvalidArgument)
	}
	sku, _, found, err := itemByText(ctx, q, name)
	if err != nil || !found {
		return "", name, err
	}
	return sku, name, nil
}

// resolveItemRefUpdate is resolveItemRef for a PATCH. Nothing sent keeps the
// stored code; a code sent is validated; a changed name is re-resolved (and
// drops the old code if it no longer resolves, so code and name never disagree);
// an unchanged name tries to fill a still-missing code.
func resolveItemRefUpdate(ctx context.Context, q deptQuerier, curName, curCode, code, name string) (string, string, error) {
	code, name = strings.TrimSpace(code), strings.TrimSpace(name)
	if code != "" {
		return resolveItemRef(ctx, q, code, name)
	}
	if name == "" || strings.EqualFold(name, strings.TrimSpace(curName)) {
		if curCode != "" {
			return curCode, name, nil
		}
		if name == "" {
			name = curName
		}
		sku, _, found, err := itemByText(ctx, q, name)
		if err != nil || !found {
			return "", name, err
		}
		return sku, name, nil
	}
	sku, _, found, err := itemByText(ctx, q, name)
	if err != nil || !found {
		return "", name, err
	}
	return sku, name, nil
}
