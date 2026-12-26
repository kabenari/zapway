-- name: ClaimBudgetAlert :execrows
INSERT INTO budget_alerts (scope_type, scope_id, period, reset_at, threshold, fired_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (scope_type, scope_id, period, reset_at, threshold) DO NOTHING;

-- name: ReleaseBudgetAlert :exec
DELETE FROM budget_alerts
WHERE scope_type = ? AND scope_id = ? AND period = ? AND reset_at = ? AND threshold = ?;
