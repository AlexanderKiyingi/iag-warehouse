package store

import "testing"

func TestLandedShare(t *testing.T) {
	for _, c := range []struct {
		name                                           string
		amount, received, onHand, stock, used, covered float64
	}{
		{"all still here", 100, 10, 10, 100, 0, 10},
		{"older stock as well", 100, 10, 50, 100, 0, 10},
		{"some used", 100, 10, 4, 40, 60, 4},
		{"all used", 100, 10, 0, 0, 100, 0},
		{"stock below zero", 100, 10, -3, 0, 100, 0},
		{"rounds and keeps the total", 100, 3, 1, 33.33, 66.67, 1},
	} {
		if stock, used, covered := landedShare(c.amount, c.received, c.onHand); stock != c.stock || used != c.used || covered != c.covered {
			t.Errorf("%s: got %v %v %v", c.name, stock, used, covered)
		}
	}
}

func TestLandedReversalTakesOutOnlyWhatIsThere(t *testing.T) {
	for _, c := range []struct {
		name                              string
		stock, covered, onHand, avg, want float64
	}{
		{"all still here", 100, 10, 10, 50, 100},
		{"half used since", 100, 10, 5, 50, 50},
		{"none left", 100, 10, 0, 50, 0},
		{"stock worth less than the cost", 100, 10, 10, 3, 30},
		{"nothing was added", 0, 0, 10, 50, 0},
	} {
		if got := landedReversal(c.stock, c.covered, c.onHand, c.avg); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
