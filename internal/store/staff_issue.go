package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Issuing to a person (HR's "Issue items"): tagged assets checked out to them,
// and counted stock (gloves, boots, overalls) issued against their department.
// HR (iag-erp) keeps who holds what; this is the store's side of it.

// StaffCatalogueAsset is a tagged asset in a bin, ready to issue.
type StaffCatalogueAsset struct {
	Tag       string  `json:"tag"`
	SerialNo  *string `json:"serial_no"`
	SKU       string  `json:"sku"`
	Name      string  `json:"name"`
	Class     string  `json:"material_class"`
	Bin       string  `json:"bin"`
	Condition string  `json:"condition"`
}

// StaffCatalogueStock is a counted item with stock a department may draw.
type StaffCatalogueStock struct {
	SKU       string  `json:"sku"`
	Name      string  `json:"name"`
	UOM       string  `json:"uom"`
	Class     string  `json:"material_class"`
	Available float64 `json:"available"`
}

type StaffCatalogue struct {
	Assets []StaffCatalogueAsset `json:"assets"`
	Stock  []StaffCatalogueStock `json:"stock"`
}

// staffStockClasses are what a person can be given from stock: not coffee
// (raw material, finished goods) and not machine spares.
var staffStockClasses = []string{"consumable", "equipment"}

// StaffCatalogue lists what can be issued to someone in department (code or
// name; empty counts every department's stock): assets sitting in a bin, and
// counted items with stock their department, or General, holds.
func (s *Store) StaffCatalogue(ctx context.Context, department string) (StaffCatalogue, error) {
	out := StaffCatalogue{Assets: []StaffCatalogueAsset{}, Stock: []StaffCatalogueStock{}}
	rows, err := s.pool.Query(ctx, `
		SELECT a.asset_tag, a.serial_no, COALESCE(i.sku, ''), `+assetName+` AS name, COALESCE(i.material_class, 'equipment'), COALESCE(b.code, ''), a.condition
		FROM wh_assets a
		LEFT JOIN wh_items i ON i.id = a.item_id
		JOIN wh_bins b ON b.id = a.current_bin_id
		WHERE a.disposed_at IS NULL AND a.checked_out_at IS NULL AND (i.id IS NULL OR i.status IN ('active', 'restricted'))
		ORDER BY name, a.asset_tag`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var a StaffCatalogueAsset
		if err := rows.Scan(&a.Tag, &a.SerialNo, &a.SKU, &a.Name, &a.Class, &a.Bin, &a.Condition); err != nil {
			rows.Close()
			return out, err
		}
		out.Assets = append(out.Assets, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}

	// Whose stock counts: the department's own pool and General ('').
	var pools []string
	if strings.TrimSpace(department) != "" {
		key, _, _, err := departmentKey(ctx, s.pool, department)
		if err != nil {
			return out, err
		}
		pools = []string{key, ""}
	}
	rows, err = s.pool.Query(ctx, `
		SELECT i.sku, i.name, i.uom, i.material_class, SUM(sb.qty - sb.reserved) AS available
		FROM wh_items i
		JOIN wh_stock_balances sb ON sb.item_id = i.id
		WHERE i.tracking_mode <> 'serial' AND i.status = 'active' AND i.material_class = ANY($1)
		  AND sb.status = 'available'
		  AND ($2::text[] IS NULL OR sb.department = ANY($2))
		GROUP BY i.id, i.sku, i.name, i.uom, i.material_class
		HAVING SUM(sb.qty - sb.reserved) > 0
		ORDER BY i.name`, staffStockClasses, pools)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var st StaffCatalogueStock
		if err := rows.Scan(&st.SKU, &st.Name, &st.UOM, &st.Class, &st.Available); err != nil {
			rows.Close()
			return out, err
		}
		out.Stock = append(out.Stock, st)
	}
	rows.Close()
	return out, rows.Err()
}

// StaffIssueInput is one handing-over: the person, the tagged assets, and
// counted items with quantities.
type StaffIssueInput struct {
	EmployeeNo string
	Name       string
	Department string
	IssuedBy   string
	Notes      string
	Tags       []string
	Stock      []StaffStockLine
	ActorID    *uuid.UUID
}

type StaffStockLine struct {
	SKU string  `json:"sku"`
	Qty float64 `json:"qty"`
}

type StaffIssueResult struct {
	Assets  []StaffCatalogueAsset `json:"assets"`
	IssueNo string                `json:"issue_no"`
	Stock   []StaffIssuedStock    `json:"stock"`
}

type StaffIssuedStock struct {
	SKU  string  `json:"sku"`
	Name string  `json:"name"`
	UOM  string  `json:"uom"`
	Qty  float64 `json:"qty"`
}

// IssueToStaff checks the assets out to the person and issues the counted
// stock against their department. The assets go in one transaction (all or
// none); the stock issue is posted first, so a shortage stops everything
// before any asset moves. Every refusal is a sentence.
func (s *Store) IssueToStaff(ctx context.Context, in StaffIssueInput) (StaffIssueResult, error) {
	res := StaffIssueResult{Assets: []StaffCatalogueAsset{}, Stock: []StaffIssuedStock{}}
	in.EmployeeNo, in.Name, in.Department = strings.TrimSpace(in.EmployeeNo), strings.TrimSpace(in.Name), strings.TrimSpace(in.Department)
	if in.EmployeeNo == "" || in.Name == "" {
		return res, fmt.Errorf("%w: say who the items are for", ErrInvalidArgument)
	}
	if in.Department == "" {
		return res, fmt.Errorf("%w: %s has no department; give them one in HR first", ErrInvalidArgument, in.Name)
	}
	if len(in.Tags) == 0 && len(in.Stock) == 0 {
		return res, fmt.Errorf("%w: add at least one item", ErrInvalidArgument)
	}
	seen := map[string]bool{}
	for i, t := range in.Tags {
		t = strings.TrimSpace(t)
		if t == "" || seen[strings.ToLower(t)] {
			return res, fmt.Errorf("%w: each asset appears once", ErrInvalidArgument)
		}
		seen[strings.ToLower(t)] = true
		in.Tags[i] = t
	}

	// Check the assets before anything moves, so a taken asset stops the lot.
	for _, tag := range in.Tags {
		var (
			disposed, out bool
			holder        string
		)
		err := s.pool.QueryRow(ctx, `SELECT disposed_at IS NOT NULL, checked_out_at IS NOT NULL, custodian FROM wh_assets WHERE asset_tag = $1`, tag).
			Scan(&disposed, &out, &holder)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return res, fmt.Errorf("%w: there is no asset tagged %s", ErrInvalidArgument, tag)
			}
			return res, err
		}
		if disposed || out {
			return res, &AssetOutError{Tag: tag, Holder: holder, Disposed: disposed}
		}
	}

	// Counted stock: one issue, posted, against the person's department.
	if len(in.Stock) > 0 {
		var lines []IssueLineInput
		names := map[uuid.UUID]StaffIssuedStock{}
		for _, l := range in.Stock {
			if l.Qty <= 0 {
				return res, fmt.Errorf("%w: give a quantity for each item from stock", ErrInvalidArgument)
			}
			var (
				id   uuid.UUID
				item StaffIssuedStock
			)
			err := s.pool.QueryRow(ctx, `SELECT id, sku, name, uom FROM wh_items WHERE sku = $1 AND tracking_mode <> 'serial' ORDER BY created_at LIMIT 1`,
				strings.TrimSpace(l.SKU)).Scan(&id, &item.SKU, &item.Name, &item.UOM)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return res, fmt.Errorf("%w: there is no stock item %s", ErrInvalidArgument, l.SKU)
				}
				return res, err
			}
			item.Qty = l.Qty
			names[id] = item
			lines = append(lines, IssueLineInput{ItemID: id, Qty: l.Qty, UOM: item.UOM})
		}
		requested := in.Name + " (" + in.EmployeeNo + ")"
		notes := strings.TrimSpace("Issued to " + requested + " by HR. " + in.Notes)
		iss, err := s.CreateIssue(ctx, CreateIssueInput{
			Department: &in.Department, CostCenter: &in.Department, RequestedBy: &requested, Notes: &notes, Lines: lines, CreatedBy: in.ActorID,
		})
		if err != nil {
			return res, err
		}
		if iss, err = s.PostIssue(ctx, iss.ID, in.ActorID); err != nil {
			// The draft stays for the store to see; it moved no stock.
			return res, err
		}
		if iss.IssueNo != nil {
			res.IssueNo = *iss.IssueNo
		}
		for _, l := range lines {
			res.Stock = append(res.Stock, names[l.ItemID])
		}
	}

	if len(in.Tags) == 0 {
		return res, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer tx.Rollback(ctx)
	for _, tag := range in.Tags {
		if _, err := s.checkOutAssetTx(ctx, tx, CheckOutAssetInput{
			AssetTag: tag, ToDepartment: in.Department, Custodian: in.Name, CustodianRef: in.EmployeeNo,
			Notes: "Issued by HR" + issuedBy(in.IssuedBy), ActorID: in.ActorID,
		}); err != nil {
			if res.IssueNo != "" {
				return res, fmt.Errorf("%w (the items from stock went out on %s)", err, res.IssueNo)
			}
			return res, err
		}
	}
	rows, err := tx.Query(ctx, `
		SELECT a.asset_tag, a.serial_no, COALESCE(i.sku, ''), `+assetName+` AS name, COALESCE(i.material_class, 'equipment'), COALESCE(b.code, ''), a.condition
		FROM wh_assets a LEFT JOIN wh_items i ON i.id = a.item_id LEFT JOIN wh_bins b ON b.id = a.checked_out_from_bin_id
		WHERE a.asset_tag = ANY($1) ORDER BY name, a.asset_tag`, in.Tags)
	if err != nil {
		return res, err
	}
	for rows.Next() {
		var a StaffCatalogueAsset
		if err := rows.Scan(&a.Tag, &a.SerialNo, &a.SKU, &a.Name, &a.Class, &a.Bin, &a.Condition); err != nil {
			rows.Close()
			return res, err
		}
		res.Assets = append(res.Assets, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	return res, tx.Commit(ctx)
}

func issuedBy(who string) string {
	if strings.TrimSpace(who) == "" {
		return ""
	}
	return " (" + strings.TrimSpace(who) + ")"
}
