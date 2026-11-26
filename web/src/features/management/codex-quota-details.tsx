type RateWindow = {
  usedPercent?: number;
  windowDurationMins?: number;
  resetsAt?: number;
};
type Bucket = {
  limitName?: string;
  normalModelSlug?: string;
  planType?: string;
  rateLimitReachedType?: string;
  spendControlReached?: boolean;
  primary?: RateWindow;
  secondary?: RateWindow;
  credits?: { balance?: string; hasCredits?: boolean; unlimited?: boolean };
  individualLimit?: {
    limit?: string;
    used?: string;
    remainingPercent?: number;
    resetsAt?: number;
  };
};
type Card = {
  title?: string;
  description?: string;
  resetType?: string;
  status?: string;
  grantedAt?: number;
  expiresAt?: number;
};
export type QuotaDetails = {
  ordinaryUsageAllowed?: boolean;
  resetCredits?: { availableCount: number | null; credits: Card[] | null };
  buckets?: Record<string, Bucket>;
};

const clock = new Intl.DateTimeFormat("zh-CN", {
  timeZone: "Asia/Shanghai",
  year: "numeric",
  month: "2-digit",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  hour12: false,
});
export const quotaTime = (seconds: number) => clock.format(seconds * 1000);

const states: Record<string, string> = {
  available: "可用",
  redeeming: "兑换中",
  redeemed: "已兑换",
  unknown: "未知",
  codexRateLimits: "Codex 额度重置",
  rate_limit_reached: "已达到额度上限",
  workspace_owner_credits_depleted: "工作空间所有者点数已用尽",
  workspace_member_credits_depleted: "工作空间成员点数已用尽",
  workspace_owner_usage_limit_reached: "已达到工作空间所有者用量上限",
  workspace_member_usage_limit_reached: "已达到工作空间成员用量上限",
};
function duration(minutes?: number) {
  if (!minutes) return "时长未提供";
  if (minutes % 1440 === 0) return `${minutes / 1440} 天`;
  if (minutes % 60 === 0) return `${minutes / 60} 小时`;
  return `${minutes} 分钟`;
}
function BucketDetails({ id, bucket: b }: { id: string; bucket: Bucket }) {
  const spend = b.individualLimit;
  return (
    <section className="codex-bucket">
      <header>
        <strong>{b.limitName || id}</strong>
        <small>
          {[b.planType, b.normalModelSlug].filter(Boolean).join(" · ")}
        </small>
      </header>
      <dl>
        {(
          [
            ["主要窗口", b.primary],
            ["次要窗口", b.secondary],
          ] as const
        ).map(([label, w]) =>
          w ? (
            <div key={label}>
              <dt>
                {label} · {duration(w.windowDurationMins)}
              </dt>
              <dd>
                {w.usedPercent == null
                  ? "用量未提供"
                  : `剩余 ${Number((100 - w.usedPercent).toFixed(1))}%`}
                {w.resetsAt ? (
                  <small>{quotaTime(w.resetsAt)} 重置</small>
                ) : null}
              </dd>
            </div>
          ) : null,
        )}
        {b.credits && (
          <div>
            <dt>额外点数</dt>
            <dd>
              {b.credits.unlimited === true
                ? "不限额"
                : (b.credits.balance ??
                  (b.credits.hasCredits == null
                    ? "余额未提供"
                    : b.credits.hasCredits
                      ? "可用，余额未提供"
                      : "无可用点数"))}
            </dd>
          </div>
        )}
        {b.rateLimitReachedType && (
          <div>
            <dt>额度限制</dt>
            <dd>{states[b.rateLimitReachedType] || b.rateLimitReachedType}</dd>
          </div>
        )}
        {b.spendControlReached != null && (
          <div>
            <dt>支出上限</dt>
            <dd>{b.spendControlReached ? "已达到" : "未达到"}</dd>
          </div>
        )}
        {spend && (
          <div>
            <dt>个人支出用量</dt>
            <dd>
              {spend.used ?? "—"} / {spend.limit ?? "—"}
              {spend.remainingPercent != null &&
                ` · 剩余 ${spend.remainingPercent}%`}
              {spend.resetsAt ? (
                <small>{quotaTime(spend.resetsAt)} 重置</small>
              ) : null}
            </dd>
          </div>
        )}
      </dl>
    </section>
  );
}

export function QuotaBreakdown({ value }: { value?: QuotaDetails }) {
  const reset = value?.resetCredits;
  const buckets = Object.entries(value?.buckets || {}).sort(([a], [b]) =>
    a.localeCompare(b),
  );
  return (
    <div className="codex-breakdown">
      <div className="codex-reset-count">
        <span>可用重置卡</span>
        <strong>
          {reset?.availableCount == null
            ? "未提供"
            : `${reset.availableCount} 张`}
        </strong>
      </div>
      {value && (
        <details>
          <summary>额度与重置卡明细</summary>
          {value.ordinaryUsageAllowed != null && (
            <p>
              套餐内用量 · {value.ordinaryUsageAllowed ? "可用" : "当前不可用"}
            </p>
          )}
          {buckets.map(([id, b]) => (
            <BucketDetails key={id} id={id} bucket={b} />
          ))}
          <section className="codex-cards">
            <strong>重置卡明细</strong>
            {reset?.credits == null ? (
              <p>服务未提供卡片明细。</p>
            ) : reset.credits.length === 0 ? (
              <p>本次返回 0 条卡片明细。</p>
            ) : (
              <>
                <small>返回 {reset.credits.length} 条明细</small>
                <ul>
                  {reset.credits.map((card, i) => (
                    <li key={i}>
                      <b>
                        {card.title ||
                          states[card.resetType || ""] ||
                          card.resetType ||
                          "重置卡"}
                      </b>
                      {card.status && (
                        <span>{states[card.status] || card.status}</span>
                      )}
                      {card.title && card.resetType && (
                        <small>
                          {states[card.resetType] || card.resetType}
                        </small>
                      )}
                      {card.description && <small>{card.description}</small>}
                      <small>
                        {card.grantedAt
                          ? `发放 ${quotaTime(card.grantedAt)} · `
                          : ""}
                        {card.expiresAt
                          ? `到期 ${quotaTime(card.expiresAt)}`
                          : "无到期时间"}
                      </small>
                    </li>
                  ))}
                </ul>
              </>
            )}
          </section>
          <small>时间均为北京时间</small>
        </details>
      )}
    </div>
  );
}
