package ibkr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

type ibkrBrokerageAccounts struct {
	SelectedAccount string `json:"selectedAccount"`
	IsPaper         *bool  `json:"isPaper"`
}

func (c *Client) requirePaperAccount(ctx context.Context) error {
	if c.cfg.Mode != execution.ModePaper || c.paperConfirmed.Load() {
		return nil
	}
	res, err := c.doGet(ctx, c.cfg.BaseURL+"/v1/api/iserver/accounts")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPaperAccountUnconfirmed, err)
	}
	if res.statusCode != http.StatusOK {
		return fmt.Errorf("%w: %w", ErrPaperAccountUnconfirmed, c.apiError("brokerage_accounts", res.statusCode, res.body))
	}
	var login ibkrBrokerageAccounts
	if err := json.Unmarshal(res.body, &login); err != nil {
		return fmt.Errorf("%w: decode brokerage accounts: %w", ErrPaperAccountUnconfirmed, err)
	}
	if login.IsPaper == nil {
		return fmt.Errorf("%w: gateway reply has no isPaper field", ErrPaperAccountUnconfirmed)
	}
	if !*login.IsPaper {
		return fmt.Errorf("%w: gateway is logged in to a live account", ErrPaperAccountUnconfirmed)
	}
	if login.SelectedAccount != strings.TrimSpace(c.cfg.AccountID) {
		return fmt.Errorf("%w: gateway has another account selected", ErrPaperAccountUnconfirmed)
	}
	c.paperConfirmed.Store(true)
	return nil
}
