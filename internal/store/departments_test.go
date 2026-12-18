package store

import (
	"errors"
	"strings"
	"testing"

	"iag-warehouse/backend/internal/models"
)

func avail(dept string, qty, reserved float64) poolState {
	return poolState{Department: dept, Exists: true, Status: models.StatusAvailable, Qty: qty, Reserved: reserved}
}

func TestPlanDepartmentDrawOwnFirstThenGeneral(t *testing.T) {
	draws, err := planDepartmentDraw("Fleet", avail("Fleet", 10, 0), avail("", 5, 0), 12, true)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(draws) != 2 || draws[0] != (poolDraw{"Fleet", 10}) || draws[1] != (poolDraw{"", 2}) {
		t.Fatalf("draws = %+v, want Fleet 10 then General 2", draws)
	}
}

func TestPlanDepartmentDrawOwnCoversLeavesGeneralAlone(t *testing.T) {
	draws, err := planDepartmentDraw("Fleet", avail("Fleet", 10, 0), avail("", 5, 0), 10, true)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(draws) != 1 || draws[0] != (poolDraw{"Fleet", 10}) {
		t.Fatalf("draws = %+v, want Fleet 10 only", draws)
	}
}

func TestPlanDepartmentDrawRespectsReservations(t *testing.T) {
	// 10 on hand, 8 reserved: only 2 free in Fleet.
	draws, err := planDepartmentDraw("Fleet", avail("Fleet", 10, 8), avail("", 5, 0), 4, true)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(draws) != 2 || draws[0] != (poolDraw{"Fleet", 2}) || draws[1] != (poolDraw{"", 2}) {
		t.Fatalf("draws = %+v", draws)
	}
}

func TestPlanDepartmentDrawShortNamesDepartment(t *testing.T) {
	_, err := planDepartmentDraw("Fleet", avail("Fleet", 1, 0), avail("", 1, 0), 3, true)
	if !errors.Is(err, ErrInsufficientStock) {
		t.Fatalf("err = %v, want insufficient stock", err)
	}
	var de *InsufficientStockError
	if !errors.As(err, &de) || de.Department != "Fleet" || !de.WithGeneral {
		t.Fatalf("err = %#v, want department Fleet with General", err)
	}
	if !strings.HasPrefix(err.Error(), "insufficient stock") || !strings.Contains(err.Error(), `"Fleet"`) {
		t.Fatalf("message %q should start with insufficient stock and name Fleet", err.Error())
	}
}

func TestPlanDepartmentDrawWithoutFallbackIgnoresGeneral(t *testing.T) {
	_, err := planDepartmentDraw("Fleet", avail("Fleet", 1, 0), avail("", 100, 0), 3, false)
	var de *InsufficientStockError
	if !errors.As(err, &de) || de.WithGeneral {
		t.Fatalf("strict draw must not count General: %v", err)
	}
}

func TestPlanDepartmentDrawGeneralLineUsesGeneralOnly(t *testing.T) {
	draws, err := planDepartmentDraw("", avail("", 5, 0), avail("", 5, 0), 5, true)
	if err != nil || len(draws) != 1 || draws[0] != (poolDraw{"", 5}) {
		t.Fatalf("draws=%+v err=%v", draws, err)
	}
	_, err = planDepartmentDraw("", avail("", 5, 0), avail("", 5, 0), 6, true)
	if !errors.Is(err, ErrInsufficientStock) || !strings.Contains(err.Error(), "General") {
		t.Fatalf("err = %v", err)
	}
}

func TestPlanDepartmentDrawMissingRowIsInsufficient(t *testing.T) {
	_, err := planDepartmentDraw("Fleet", poolState{Department: "Fleet"}, poolState{}, 1, true)
	if !errors.Is(err, ErrInsufficientStock) {
		t.Fatalf("err = %v", err)
	}
}

func TestPlanDepartmentDrawHeldStockIsNotAvailable(t *testing.T) {
	held := poolState{Department: "Fleet", Exists: true, Status: models.StatusHold, Qty: 10}
	if _, err := planDepartmentDraw("Fleet", held, poolState{}, 1, false); !errors.Is(err, ErrStockNotAvailable) {
		t.Fatalf("held only row: err = %v, want ErrStockNotAvailable", err)
	}
	// General can still cover a department whose own stock is held.
	draws, err := planDepartmentDraw("Fleet", held, avail("", 3, 0), 2, true)
	if err != nil || len(draws) != 1 || draws[0] != (poolDraw{"", 2}) {
		t.Fatalf("draws=%+v err=%v", draws, err)
	}
}

func TestPlanDepartmentDrawZeroQty(t *testing.T) {
	draws, err := planDepartmentDraw("Fleet", poolState{}, poolState{}, 0, true)
	if err != nil || draws != nil {
		t.Fatalf("draws=%+v err=%v", draws, err)
	}
}

func TestParseDepartmentParam(t *testing.T) {
	if ParseDepartmentParam("") != nil || ParseDepartmentParam("   ") != nil {
		t.Fatal("empty must mean not sent")
	}
	for _, g := range []string{"General", "general", " GENERAL "} {
		if p := ParseDepartmentParam(g); p == nil || *p != "" {
			t.Fatalf("%q must mean General (\"\")", g)
		}
	}
	if p := ParseDepartmentParam("  Fleet "); p == nil || *p != "Fleet" {
		t.Fatalf("named department must be trimmed: %v", p)
	}
}

func TestResolveLineDepartment(t *testing.T) {
	if got := ResolveLineDepartment(nil, " Fleet "); got != "Fleet" {
		t.Fatalf("default = %q, want the item's trimmed department", got)
	}
	empty := ""
	if got := ResolveLineDepartment(&empty, "Fleet"); got != "" {
		t.Fatalf("explicit General = %q", got)
	}
	m := " Maintenance "
	if got := ResolveLineDepartment(&m, "Fleet"); got != "Maintenance" {
		t.Fatalf("explicit = %q", got)
	}
}

func TestValidateDepartmentTransfer(t *testing.T) {
	if err := ValidateDepartmentTransfer("Fleet", "Fleet", 1); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("same department: %v", err)
	}
	if err := ValidateDepartmentTransfer("Fleet", "", 0); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("zero qty: %v", err)
	}
	if err := ValidateDepartmentTransfer("Fleet", "", -1); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("negative qty: %v", err)
	}
	if err := ValidateDepartmentTransfer("", "Fleet", 2); err != nil {
		t.Fatalf("valid: %v", err)
	}
}

func TestLowStockReorderPrefersThresholdQty(t *testing.T) {
	if got := lowStockReorder(4, 10, 0, 25); got != 25 {
		t.Fatalf("threshold reorder = %v, want 25", got)
	}
	if got := lowStockReorder(4, 10, 50, 0); got != 46 {
		t.Fatalf("item levels = %v, want 46", got)
	}
}
