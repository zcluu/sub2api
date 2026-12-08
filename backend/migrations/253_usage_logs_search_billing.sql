-- Web search surcharge snapshot on usage logs.
--
-- Server-side search (OpenAI hosted web search / Grok native search) is billed
-- as an additive surcharge on top of token cost, and was previously folded into
-- total_cost with no way to show it separately in the usage record.
--
-- search_count: number of billed server-side search calls.
-- search_cost:  base surcharge before the rate multiplier (already included in
--               total_cost / actual_cost).

ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS search_count INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS search_cost DECIMAL(20, 10) NOT NULL DEFAULT 0;

COMMENT ON COLUMN usage_logs.search_count IS
    'Billed server-side web search calls (OpenAI hosted web search / Grok native search)';

COMMENT ON COLUMN usage_logs.search_cost IS
    'Base web search surcharge before rate multiplier; already included in total_cost';
