package store

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"iag-warehouse/backend/internal/models"
)

func TestCheckRackForBin(t *testing.T) {
	zone, other := uuid.New(), uuid.New()
	active := rackRef{ID: uuid.New(), Code: "R1", ZoneID: zone, Status: models.RackActive}
	retired := rackRef{ID: uuid.New(), Code: "R2", ZoneID: zone, Status: models.RackRetired}

	if err := checkRackForBin(active, zone, uuid.Nil); err != nil {
		t.Errorf("active rack in same zone: %v", err)
	}
	if err := checkRackForBin(active, other, uuid.Nil); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("rack in another zone: got %v, want ErrInvalidArgument", err)
	}
	if err := checkRackForBin(retired, zone, uuid.Nil); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("retired rack for a new bin: got %v, want ErrInvalidArgument", err)
	}
	if err := checkRackForBin(retired, zone, retired.ID); err != nil {
		t.Errorf("bin already in the retired rack: %v", err)
	}
}
