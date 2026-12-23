package ibkr

import (
	"context"
	"errors"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

func TestOpenOrderRowWithoutQuantitiesIsInvalid(t *testing.T) {
	for name, quantities := range map[string]string{
		"filled quantity missing": `"totalSize":5.0`,
		"filled quantity null":    `"totalSize":5.0,"filledQuantity":null`,
		"total size missing":      `"filledQuantity":0.0`,
		"total size empty":        `"totalSize":"","filledQuantity":0.0`,
	} {
		t.Run(name, func(t *testing.T) {
			script := &liveOrdersScript{replies: []string{`{"orders":[{"orderId":99,"ticker":"IBM","side":"BUY","status":"Submitted",` + quantities + `}],"snapshot":true}`}}
			c := newScriptedClient(t, nil, script.serve)
			state, err := c.FetchAccountState(context.Background())
			if !errors.Is(err, execution.ErrPayloadInvalid) {
				t.Fatalf("expected ErrPayloadInvalid, got open=%+v err=%v", state.OpenOrders, err)
			}
		})
	}
}
