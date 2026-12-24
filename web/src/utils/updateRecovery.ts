export interface HealthSnapshot {
  ok?: boolean;
  caddy_ready?: boolean;
  caddy_installed?: boolean;
  caddy_running?: boolean;
}

/**
 * Decides when the panel self-update wait loop may consider the new Viya
 * process online.
 * - Immediately succeeds once the panel reports `ok` and either Caddy is ready
 *   or no Caddy core is installed (panel-only update in degraded mode).
 * - If Caddy exists but stays unready (e.g. a pre-existing port-80 conflict),
 *   succeed after a 10-second grace period so operators aren't shown a false
 *   timeout error even though the panel itself upgraded cleanly.
 */
export function shouldFinishVersionWait(
  health: HealthSnapshot | null | undefined,
  elapsedSinceVersionMs: number,
): boolean {
  if (!health?.ok) return false;
  if (health.caddy_ready || health.caddy_installed === false) return true;
  return elapsedSinceVersionMs >= 10_000;
}

/**
 * Detects a reverse-proxy interruption caused by Caddy restarting mid-request:
 * either a fetch TypeError (status === null) or a 502/503/504 response that
 * does not carry a Viya JSON `error` string.
 */
export function isRecoverableProxyDisconnect(
  status: number | null,
  body: unknown,
): boolean {
  if (status === null) return true;
  if (status !== 502 && status !== 503 && status !== 504) return false;
  if (body && typeof body === "object" && "error" in body) {
    const errVal = (body as { error?: unknown }).error;
    if (typeof errVal === "string" && errVal.trim().length > 0) return false;
  }
  return true;
}

/**
 * Ignores stale progress snapshots left over from a previous engine update run
 * when a new run's POST is still being accepted by the backend.
 */
export function shouldIgnoreProgressSnapshot(
  snapshotRunId: unknown,
  initialRunId: number,
): boolean {
  const seen = Number(snapshotRunId) || 0;
  return initialRunId > 0 && seen > 0 && seen <= initialRunId;
}
