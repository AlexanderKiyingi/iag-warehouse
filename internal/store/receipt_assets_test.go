package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestSplitCostAddsUpToTheLine(t *testing.T) {
	for _, tc := range []struct {
		qty, cost float64
		n         int
		want      []string
	}{
		{3, 33.3333, 3, []string{"33.33", "33.33", "33.34"}},
		{2, 1000, 2, []string{"1000.00", "1000.00"}},
		{1, 0, 1, []string{"0.00"}},
		{2, 0.03, 2, []string{"0.03", "0.03"}},
	} {
		if got := splitCost(tc.qty, tc.cost, tc.n); !slices.Equal(got, tc.want) {
			t.Errorf("splitCost(%v, %v) = %v, want %v", tc.qty, tc.cost, got, tc.want)
		}
	}
}

func TestCheckReceivedUnits(t *testing.T) {
	line, other := uuid.New(), uuid.New()
	need := map[uuid.UUID]receiptAssetLine{line: {id: line, qty: 2, name: "Roaster"}}
	for name, tc := range map[string]struct {
		units []ReceivedUnit
		ok    bool
	}{
		"one per unit":      {[]ReceivedUnit{{line, " me1 ", "S1"}, {line, "ME2", ""}}, true},
		"none given":        {nil, false},
		"one short":         {[]ReceivedUnit{{line, "ME1", ""}}, false},
		"one too many":      {[]ReceivedUnit{{line, "ME1", ""}, {line, "ME2", ""}, {line, "ME3", ""}}, false},
		"same tag twice":    {[]ReceivedUnit{{line, "ME1", ""}, {line, "me1", ""}}, false},
		"blank":             {[]ReceivedUnit{{line, "ME1", ""}, {line, " ", ""}}, false},
		"not for a label":   {[]ReceivedUnit{{line, "ME/1", ""}, {line, "ME2", ""}}, false},
		"line not an asset": {[]ReceivedUnit{{line, "ME1", ""}, {line, "ME2", ""}, {other, "ME3", ""}}, false},
	} {
		got, err := checkReceivedUnits(need, tc.units)
		if (err == nil) != tc.ok || (err != nil && !errors.Is(err, ErrInvalidArgument)) {
			t.Errorf("%s: err = %v", name, err)
		}
		if tc.ok && got[line][0].Tag != "ME1" {
			t.Errorf("%s: %v", name, got)
		}
	}
	half := map[uuid.UUID]receiptAssetLine{line: {id: line, qty: 1.5, name: "Roaster"}}
	if _, err := checkReceivedUnits(half, []ReceivedUnit{{line, "ME1", ""}}); err == nil {
		t.Error("half a machine was accepted")
	}
}
