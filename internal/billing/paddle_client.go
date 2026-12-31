package billing

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/domain"
)

const (
	devPriceProMonthly    = "pri_dev_pro_monthly"
	devPriceProYearly     = "pri_dev_pro_yearly"
	devPriceGrowthMonthly = "pri_dev_growth_monthly"
	devPriceGrowthYearly  = "pri_dev_growth_yearly"
)

// PriceCatalog maps RoadKo plans and billing cycles to Paddle Price IDs (and back for webhooks).
type PriceCatalog struct {
	ProMonthly    string
	ProYearly     string
	GrowthMonthly string
	GrowthYearly  string
}

// WithDevFallbacks returns a copy with deterministic local dev price IDs populated for any empty slots.
func (c PriceCatalog) WithDevFallbacks() PriceCatalog {
	out := c
	if strings.TrimSpace(out.ProMonthly) == "" {
		out.ProMonthly = devPriceProMonthly
	}
	if strings.TrimSpace(out.ProYearly) == "" {
		out.ProYearly = devPriceProYearly
	}
	if strings.TrimSpace(out.GrowthMonthly) == "" {
		out.GrowthMonthly = devPriceGrowthMonthly
	}
	if strings.TrimSpace(out.GrowthYearly) == "" {
		out.GrowthYearly = devPriceGrowthYearly
	}
	return out
}

// PriceIDFor returns the Paddle Price ID for the requested paid plan and billing cycle.
func (c PriceCatalog) PriceIDFor(plan domain.WorkspacePlan, cycle domain.BillingCycle) (string, bool) {
	var id string
	switch plan {
	case domain.PlanPro:
		if cycle == domain.BillingCycleYearly {
			id = c.ProYearly
		} else {
			id = c.ProMonthly
		}
	case domain.PlanGrowth:
		if cycle == domain.BillingCycleYearly {
			id = c.GrowthYearly
		} else {
			id = c.GrowthMonthly
		}
	default:
		return "", false
	}
	id = strings.TrimSpace(id)
	return id, id != ""
}

// PlanForPriceID reverse-maps a Paddle Price ID to a RoadKo paid plan tier.
func (c PriceCatalog) PlanForPriceID(priceID string) (domain.WorkspacePlan, bool) {
	id := strings.TrimSpace(priceID)
	if id == "" {
		return "", false
	}
	switch id {
	case strings.TrimSpace(c.ProMonthly), strings.TrimSpace(c.ProYearly):
		return domain.PlanPro, true
	case strings.TrimSpace(c.GrowthMonthly), strings.TrimSpace(c.GrowthYearly):
		return domain.PlanGrowth, true
	default:
		return "", false
	}
}

// CreateTransactionRequest contains parameters to create a Paddle checkout transaction.
type CreateTransactionRequest struct {
	PriceID    string
	ReturnURL  string
	CustomData map[string]string
}

// CreateTransactionResponse captures the transaction ID and hosted checkout URL from Paddle.
type CreateTransactionResponse struct {
	TransactionID string
	CheckoutURL   string
}

// CheckoutClient abstracts Paddle Transactions API calls so local dev and tests can substitute drivers.
type CheckoutClient interface {
	Mode() string
	IsConfigured() bool
	CreateTransaction(ctx context.Context, req CreateTransactionRequest) (CreateTransactionResponse, error)
}

// HTTPPaddleClient creates real Paddle Billing v2 transactions over HTTPS.
type HTTPPaddleClient struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// NewHTTPPaddleClient builds a Paddle Billing v2 HTTP client.
func NewHTTPPaddleClient(baseURL, apiKey string, httpClient *http.Client) *HTTPPaddleClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &HTTPPaddleClient{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		apiKey:     strings.TrimSpace(apiKey),
		httpClient: httpClient,
	}
}

func (c *HTTPPaddleClient) Mode() string       { return "paddle_api" }
func (c *HTTPPaddleClient) IsConfigured() bool { return c.apiKey != "" && c.baseURL != "" }

type paddleCreateTxnBody struct {
	Items      []paddleTxnItem    `json:"items"`
	CustomData map[string]string  `json:"custom_data,omitempty"`
	Checkout   *paddleTxnCheckout `json:"checkout,omitempty"`
}

type paddleTxnItem struct {
	PriceID  string `json:"price_id"`
	Quantity int    `json:"quantity"`
}

type paddleTxnCheckout struct {
	URL string `json:"url"`
}

type paddleCreateTxnResponse struct {
	Data struct {
		ID       string `json:"id"`
		Checkout struct {
			URL string `json:"url"`
		} `json:"checkout"`
	} `json:"data"`
	Error *struct {
		Type   string `json:"type"`
		Code   string `json:"code"`
		Detail string `json:"detail"`
	} `json:"error"`
}

// CreateTransaction calls POST /transactions on Paddle Billing API.
func (c *HTTPPaddleClient) CreateTransaction(ctx context.Context, req CreateTransactionRequest) (CreateTransactionResponse, error) {
	if !c.IsConfigured() {
		return CreateTransactionResponse{}, domain.ErrProviderNotConfigured
	}

	payload := paddleCreateTxnBody{
		Items: []paddleTxnItem{{
			PriceID:  req.PriceID,
			Quantity: 1,
		}},
		CustomData: req.CustomData,
	}
	if strings.TrimSpace(req.ReturnURL) != "" {
		payload.Checkout = &paddleTxnCheckout{URL: strings.TrimSpace(req.ReturnURL)}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return CreateTransactionResponse{}, fmt.Errorf("billing: marshal paddle transaction request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/transactions", bytes.NewReader(bodyBytes))
	if err != nil {
		return CreateTransactionResponse{}, fmt.Errorf("billing: build paddle request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return CreateTransactionResponse{}, fmt.Errorf("%w: paddle request failed: %v", domain.ErrBillingProviderError, err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return CreateTransactionResponse{}, fmt.Errorf("%w: read paddle response: %v", domain.ErrBillingProviderError, err)
	}

	var parsed paddleCreateTxnResponse
	_ = json.Unmarshal(respBody, &parsed)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := fmt.Sprintf("HTTP %d", resp.StatusCode)
		if parsed.Error != nil && parsed.Error.Code != "" {
			detail = fmt.Sprintf("HTTP %d (%s: %s)", resp.StatusCode, parsed.Error.Code, parsed.Error.Detail)
		}
		return CreateTransactionResponse{}, fmt.Errorf("%w: paddle transactions api returned %s", domain.ErrBillingProviderError, detail)
	}

	if strings.TrimSpace(parsed.Data.ID) == "" {
		return CreateTransactionResponse{}, fmt.Errorf("%w: paddle response missing transaction id", domain.ErrBillingProviderError)
	}

	checkoutURL := strings.TrimSpace(parsed.Data.Checkout.URL)
	if checkoutURL == "" {
		checkoutURL = req.ReturnURL
	}
	return CreateTransactionResponse{
		TransactionID: parsed.Data.ID,
		CheckoutURL:   checkoutURL,
	}, nil
}

// DevMockPaddleClient generates deterministic local sandbox checkout URLs without outbound network calls.
// Only used in non-production environments when PADDLE_API_KEY is unset.
type DevMockPaddleClient struct {
	appBaseURL string
}

// NewDevMockPaddleClient constructs a local-only mock Paddle checkout driver.
func NewDevMockPaddleClient(appBaseURL string) *DevMockPaddleClient {
	return &DevMockPaddleClient{
		appBaseURL: strings.TrimRight(strings.TrimSpace(appBaseURL), "/"),
	}
}

func (c *DevMockPaddleClient) Mode() string       { return "dev_mock" }
func (c *DevMockPaddleClient) IsConfigured() bool { return false }

// CreateTransaction creates a simulated Paddle transaction ID and local redirect URL.
func (c *DevMockPaddleClient) CreateTransaction(_ context.Context, req CreateTransactionRequest) (CreateTransactionResponse, error) {
	txnID := "txn_dev_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:20]

	base := req.ReturnURL
	if strings.TrimSpace(base) == "" {
		base = c.appBaseURL + "/billing"
	}
	u, err := url.Parse(base)
	if err != nil {
		return CreateTransactionResponse{}, fmt.Errorf("billing: invalid mock return url: %w", err)
	}
	q := u.Query()
	q.Set("mock_checkout", "1")
	q.Set("transaction_id", txnID)
	q.Set("price_id", req.PriceID)
	if plan := req.CustomData["plan"]; plan != "" {
		q.Set("plan", plan)
	}
	u.RawQuery = q.Encode()

	return CreateTransactionResponse{
		TransactionID: txnID,
		CheckoutURL:   u.String(),
	}, nil
}

// UnconfiguredPaddleClient fails closed in production when Paddle credentials are not configured.
type UnconfiguredPaddleClient struct{}

func (UnconfiguredPaddleClient) Mode() string       { return "unconfigured" }
func (UnconfiguredPaddleClient) IsConfigured() bool { return false }
func (UnconfiguredPaddleClient) CreateTransaction(_ context.Context, _ CreateTransactionRequest) (CreateTransactionResponse, error) {
	return CreateTransactionResponse{}, domain.ErrProviderNotConfigured
}
