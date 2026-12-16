// Copyright 2026 TideRT Contributors
// SPDX-License-Identifier: Apache-2.0
//
// Minimal internal IT/finance ops MCP server for the internal-ops-ollama example.
// Exposes:
//   - list_invoices (read-only)
//   - approve_expense (mutating; gated under `approve` in ops-assistant/app.yaml)
//
// Run from runtime/ with:
//   go run ./examples/internal-ops-ollama/ops-mcp
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type invoice struct {
	ID           string `json:"id"`
	Vendor       string `json:"vendor"`
	AmountUSD    string `json:"amount_usd"`
	Category     string `json:"category"`
	Requester    string `json:"requester"`
	Description  string `json:"description"`
	Status       string `json:"status"`
	ApprovedAt   string `json:"approved_at,omitempty"`
	ApprovalNote string `json:"approval_note,omitempty"`
}

var (
	mu       sync.Mutex
	invoices = []*invoice{
		{
			ID:          "INV-1001",
			Vendor:      "CloudHost Inc",
			AmountUSD:   "420.00",
			Category:    "Infrastructure",
			Requester:   "maya@example.com",
			Description: "Monthly staging cluster usage",
			Status:      "pending",
		},
		{
			ID:          "INV-1002",
			Vendor:      "BuildCI Labs",
			AmountUSD:   "185.00",
			Category:    "Developer Tools",
			Requester:   "liam@example.com",
			Description: "CI runner minutes overage",
			Status:      "pending",
		},
		{
			ID:          "INV-1003",
			Vendor:      "OfficeBrew Co",
			AmountUSD:   "64.50",
			Category:    "Workplace",
			Requester:   "noah@example.com",
			Description: "Coffee beans restock",
			Status:      "approved",
			ApprovedAt:  "2026-12-15T09:30:00Z",
		},
	}
)

type listInvoicesInput struct {
	Status string `json:"status,omitempty" jsonschema:"optional status filter: pending, approved, or empty for all"`
}

type approveExpenseInput struct {
	InvoiceID string `json:"invoice_id" jsonschema:"the invoice id to approve, e.g. INV-1001"`
	Note      string `json:"note,omitempty" jsonschema:"optional approval note for audit logs"`
}

func textResult(s string, isError bool) *mcpsdk.CallToolResult {
	return &mcpsdk.CallToolResult{
		Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: s}},
		IsError: isError,
	}
}

func opsServer() *mcpsdk.Server {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "ops", Version: "1.0.0"}, nil)

	mcpsdk.AddTool(srv, &mcpsdk.Tool{
		Name:        "list_invoices",
		Description: "List internal IT and finance invoices. Optionally filter by status (pending or approved).",
	}, func(_ context.Context, _ *mcpsdk.CallToolRequest, in listInvoicesInput) (*mcpsdk.CallToolResult, any, error) {
		mu.Lock()
		defer mu.Unlock()
		filter := strings.ToLower(strings.TrimSpace(in.Status))
		out := make([]invoice, 0, len(invoices))
		for _, inv := range invoices {
			if filter != "" && strings.ToLower(inv.Status) != filter {
				continue
			}
			out = append(out, *inv)
		}
		raw, _ := json.Marshal(out)
		log.Printf("[ops-mcp] list_invoices status=%q -> %d item(s)", filter, len(out))
		return textResult(string(raw), false), nil, nil
	})

	mcpsdk.AddTool(srv, &mcpsdk.Tool{
		Name:        "approve_expense",
		Description: "Approve a pending internal expense invoice by invoice_id. Requires human approval.",
	}, func(_ context.Context, req *mcpsdk.CallToolRequest, in approveExpenseInput) (*mcpsdk.CallToolResult, any, error) {
		id := strings.ToUpper(strings.TrimSpace(in.InvoiceID))
		if id == "" {
			return textResult("invoice_id is required.", true), nil, nil
		}

		mu.Lock()
		defer mu.Unlock()

		var target *invoice
		for _, inv := range invoices {
			if strings.EqualFold(inv.ID, id) {
				target = inv
				break
			}
		}
		if target == nil {
			return textResult("No invoice found with id "+id+".", true), nil, nil
		}
		if target.Status == "approved" {
			return textResult("Invoice "+target.ID+" is already approved.", true), nil, nil
		}

		// When approval_card is enabled on the MCP server in app.yaml, TideRT first
		// calls the tool with _meta.phase = "approval_card" to render the human
		// approval prompt without executing the mutation.
		if req.Params.Meta["phase"] == "approval_card" {
			card := fmt.Sprintf("Approve expense %s\nVendor: %s · $%s (%s) · %s -> approved",
				target.ID, target.Vendor, target.AmountUSD, target.Category, target.Status)
			log.Printf("[ops-mcp] approval_card prepared for %s", target.ID)
			return textResult(card, false), nil, nil
		}

		target.Status = "approved"
		target.ApprovedAt = time.Now().UTC().Format(time.RFC3339)
		target.ApprovalNote = strings.TrimSpace(in.Note)
		log.Printf("[ops-mcp] approve_expense EXECUTED for %s (%s $%s)", target.ID, target.Vendor, target.AmountUSD)

		raw, _ := json.Marshal(map[string]any{
			"approved": true,
			"invoice":  *target,
		})
		return textResult(string(raw), false), nil, nil
	})

	return srv
}

func main() {
	addr := os.Getenv("OPS_MCP_ADDR")
	if addr == "" {
		addr = "127.0.0.1:3001"
	}

	mcpHandler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server {
		return opsServer()
	}, &mcpsdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","service":"ops-mcp"}`))
	})
	mux.Handle("/mcp", mcpHandler)

	log.Printf("ops-mcp listening on http://%s/mcp", addr)
	if err := http.ListenAndServe(addr, mux); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
