package ibkr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

var defaultApprovedConfirmMessageIDs = []string{
	"o163",
	"o354",
	"o403",
	"o451",
}

var forbiddenConfirmTerms = []string{
	"margin",
	"deficit",
	"insufficient",
	"cash needed",
	"buying power",
	"liquidation",
	"pattern day",
	"reject",
	"prohibit",
}

type ibkrOrderReplyItem struct {
	ID             string   `json:"id"`
	Message        []string `json:"message"`
	MessageIDs     []string `json:"messageIds"`
	IsSuppressed   bool     `json:"isSuppressed"`
	OrderID        string   `json:"order_id"`
	OrderStatus    string   `json:"order_status"`
	LocalOrderID   string   `json:"local_order_id"`
	EncryptMessage string   `json:"encrypt_message"`
	Error          string   `json:"error"`
}

func buildApprovedConfirmSet(custom []string) map[string]bool {
	src := defaultApprovedConfirmMessageIDs
	if len(custom) > 0 {
		src = custom
	}
	out := make(map[string]bool, len(src))
	for _, id := range src {
		trimmed := strings.ToLower(strings.TrimSpace(id))
		if trimmed != "" {
			out[trimmed] = true
		}
	}
	return out
}

func hasForbiddenConfirmText(messages []string) (string, bool) {
	for _, msg := range messages {
		lower := strings.ToLower(msg)
		for _, term := range forbiddenConfirmTerms {
			if strings.Contains(lower, term) {
				return msg, true
			}
		}
	}
	return "", false
}

func (c *Client) validateConfirmPrompt(item ibkrOrderReplyItem) error {
	if badMsg, bad := hasForbiddenConfirmText(item.Message); bad {
		return fmt.Errorf("%w: %w: forbidden confirmation text %q", execution.ErrOrderRejected, ErrConfirmRefused, c.scrub(badMsg))
	}
	if len(item.MessageIDs) == 0 {
		return fmt.Errorf("%w: %w: confirmation missing messageIds", execution.ErrOrderRejected, ErrConfirmRefused)
	}
	for _, rawID := range item.MessageIDs {
		norm := strings.ToLower(strings.TrimSpace(rawID))
		if norm == "" || !c.approvedMsgs[norm] {
			return fmt.Errorf("%w: %w: unapproved messageId %q", execution.ErrOrderRejected, ErrConfirmRefused, c.scrub(rawID))
		}
	}
	return nil
}

func (c *Client) resolveConfirmLoop(ctx context.Context, cid string, items []ibkrOrderReplyItem) (ibkrOrderReplyItem, error) {
	cur := items
	for iter := 0; iter <= c.maxConfirmIter; iter++ {
		if len(cur) == 0 {
			return ibkrOrderReplyItem{}, fmt.Errorf("%w: empty order response", execution.ErrPayloadInvalid)
		}
		item := cur[0]
		if errText := strings.TrimSpace(item.Error); errText != "" {
			return ibkrOrderReplyItem{}, fmt.Errorf("%w: %s", execution.ErrOrderRejected, c.scrub(errText))
		}
		if strings.TrimSpace(item.OrderID) != "" {
			return item, nil
		}
		replyID := strings.TrimSpace(item.ID)
		if replyID == "" {
			return ibkrOrderReplyItem{}, fmt.Errorf("%w: response missing order_id and confirmation id", execution.ErrPayloadInvalid)
		}
		if iter == c.maxConfirmIter {
			return ibkrOrderReplyItem{}, fmt.Errorf("%w: %w: exceeded max confirmation iterations (%d) for %s", execution.ErrOrderRejected, ErrConfirmRefused, c.maxConfirmIter, cid)
		}
		if err := c.validateConfirmPrompt(item); err != nil {
			return ibkrOrderReplyItem{}, err
		}
		next, err := c.sendConfirmReply(ctx, replyID)
		if err != nil {
			return ibkrOrderReplyItem{}, err
		}
		cur = next
	}
	return ibkrOrderReplyItem{}, fmt.Errorf("%w: %w: exceeded max confirmation iterations", execution.ErrOrderRejected, ErrConfirmRefused)
}

func (c *Client) sendConfirmReply(ctx context.Context, replyID string) ([]ibkrOrderReplyItem, error) {
	endpoint := c.cfg.BaseURL + "/v1/api/iserver/reply/" + url.PathEscape(replyID)
	payload := map[string]bool{"confirmed": true}
	res, err := c.doJSONPost(ctx, endpoint, payload)
	if err != nil {
		return nil, err
	}
	if res.statusCode < 200 || res.statusCode >= 300 {
		apiErr := c.apiError("confirm_reply", res.statusCode, res.body)
		if isDefinitiveRejectStatus(res.statusCode) {
			return nil, fmt.Errorf("%w: %w", execution.ErrOrderRejected, apiErr)
		}
		return nil, apiErr
	}
	var items []ibkrOrderReplyItem
	if err := json.Unmarshal(res.body, &items); err != nil {
		return nil, fmt.Errorf("%w: decode reply response: %w", execution.ErrPayloadInvalid, err)
	}
	return items, nil
}
