package llm

import "testing"

func TestPriceTableRateSlashModelsAndEmpty(t *testing.T) {
	prices, err := LoadPrices("")
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{
		"anthropic/claude-sonnet-4",
		"openai/gpt-5",
		"openrouter/meta-llama/llama-3.3-70b-instruct",
	} {
		cost, ok := prices.Rate(model, 1_000_000, 500_000)
		if !ok || cost <= 0 {
			t.Fatalf("Rate(%q) = (%d, %v), want positive matched cost", model, cost, ok)
		}
	}

	custom := &PriceTable{
		AsOf: "2026-07-06",
		Models: []ModelPrice{
			{Match: "anthropic/*", InputPerMTokUSD: 3_000_000, OutputPerMTok: 15_000_000},
			{Match: "openai/gpt-?", InputPerMTokUSD: 2_000_000, OutputPerMTok: 8_000_000},
		},
	}
	if cost, ok := custom.Rate("anthropic/claude-sonnet-4", 1_000_000, 0); !ok || cost != 3_000_000 {
		t.Fatalf("custom anthropic/* = (%d, %v), want (3000000, true)", cost, ok)
	}
	if cost, ok := custom.Rate("openai/gpt-5", 0, 1_000_000); !ok || cost != 8_000_000 {
		t.Fatalf("custom openai/gpt-? = (%d, %v), want (8000000, true)", cost, ok)
	}
	if cost, ok := custom.Rate("other/model", 1000, 1000); ok || cost != 0 {
		t.Fatalf("unmatched model = (%d, %v), want (0, false)", cost, ok)
	}

	empty := &PriceTable{}
	if cost, ok := empty.Rate("gpt-5", 1000, 1000); ok || cost != 0 {
		t.Fatalf("empty table = (%d, %v), want (0, false)", cost, ok)
	}
}
