package postgres

import (
	"testing"

	"trample-back/internal/domain/sale"
)

func TestDeliveredOnApproval(t *testing.T) {
	cases := []struct {
		name        string
		fulfillment string
		review      bool
		want        bool
	}{
		{"recogida aprobada", sale.FulfillmentPickup, false, true},
		{"recogida en revisión", sale.FulfillmentPickup, true, false},
		{"envío aprobado", sale.FulfillmentShipping, false, false},
		{"envío en revisión", sale.FulfillmentShipping, true, false},
	}
	for _, c := range cases {
		if got := deliveredOnApproval(c.fulfillment, c.review); got != c.want {
			t.Errorf("%s: deliveredOnApproval = %v, se esperaba %v", c.name, got, c.want)
		}
	}
}
