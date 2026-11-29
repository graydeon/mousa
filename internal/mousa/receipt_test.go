package mousa

import (
	"encoding/json"
	"os"
	"testing"
)

func TestReceiptVectors(t *testing.T) {
	var fixtures struct {
		PublicKey string `json:"public_key"`
		Vectors   []struct {
			Name  string
			Valid bool
			Wire  string
		}
	}
	wire, err := os.ReadFile("testdata/receipt-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(wire, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range fixtures.Vectors {
		t.Run(fixture.Name, func(t *testing.T) {
			receipt, err := ParseReceipt([]byte(fixture.Wire))
			if err == nil {
				_, err = receipt.Verify(fixtures.PublicKey, "")
			}
			if (err == nil) != fixture.Valid {
				t.Fatalf("verify error = %v, want valid = %v", err, fixture.Valid)
			}
		})
	}
}
