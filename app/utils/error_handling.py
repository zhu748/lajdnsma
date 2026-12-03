"""上游错误处理：失败分类（quota/dead/transient）、冷却调度、
错误脱敏与客户端消息翻译。"""
import json
import httpx
import logging
import asyncio
import re
from app.utils.logging import log

# Cleanup: `requests` 依赖已移除 —— 全部出站请求已统一走共享的 httpx
# AsyncClient，旧的 requests.exceptions.* isinstance 分支永远不会命中。

logger = logging.getLogger("my_logger")


# ---------------------------------------------------------------------------
# Key-cooldown activation (round 4) + key-affinity retry (round 7)
# ---------------------------------------------------------------------------
# CRITICAL FIX: 全部 5 条真实请求路径（nonstream_completion /
# nonstream_status_handlers / native_stream_handlers / fake_stream_handlers /
# fake_stream_batch_runner）在异常分支调用的都是同步的
# handle_gemini_error()——它此前只记日志、从不触发 mark_key_failure()。
# （历史遗留的 handle_api_error() 曾是唯一会做冷却标记的入口，但全仓
# 无任何调用方，已删除；其冷却/切换语义由下方的 schedule_key_cooldown
# 与 _key_failure_kinds 承接。）
# 结果：429（限流）的密钥从未进入冷却，下一次 select_valid_api_keys
# 会再次选中同一个密钥 → 反复撞 429 → 持续限流甚至账号被风控升级，
# 这正是"密钥池被谷歌识别"的最典型加速器。
#
# 修复：handle_gemini_error() 在解析出上游 HTTP 状态码后，通过
# fire-and-forget 任务调度 mark_key_failure()（保持同步签名不变，
# 所有既有调用点零改动）。任务引用由模块级 set 持有，防止被 GC。
#
# Round 7（key 亲和重试）: 冷却触发条件收紧为"配额耗尽（429）+
# 密钥失效（401/403）"两类 —— 500/503 与网络类错误不再触发冷却，
# 重试循环通过 preferred_keys 机制继续用原 key 退避重试（用户策略：
# 只有配额耗尽才换 key）。
_cooldown_tasks: set = set()

# Round 7（key 亲和重试）：只有"配额耗尽"（429）与"密钥已死"
# （401/403，重试永远不可能成功）才触发冷却并轮换 key。
# 500/503（上游内部错误/过载）与网络类故障（超时/连接失败/DNS/TLS）
# 是**与 key 无关**的瞬时故障 —— 换 key 既不能提高成功率，反而会把
# 轮换行为暴露给上游风控（多 key 池的典型指纹）。此类错误一律
# 用原 key 带退避重试（见 _classify_failure / should_retry_same_key）。
_COOLDOWN_ELIGIBLE_STATUS = {429, 401, 403}

# Round 7: 同步记录每个 key 最近一次失败的类别。
#
# 为什么需要它（而不是直接查冷却状态）：冷却标记是 fire-and-forget
# 任务（见 schedule_key_cooldown），事件循环调度时序不保证在下一批
# 选 key 之前完成；重试循环需要一个**同步、确定**的信号来判断
# "这个 key 刚才的失败是不是配额耗尽"，从而决定下一批是换 key
# 还是继续用原 key。记录在 handle_gemini_error 入口处同步写入
# （所有 5 条真实请求路径都会经过它），失败类别含义：
#   "quota"     —— 429：配额耗尽（分钟级/日级），必须换 key
#   "dead"      —— 401/403：密钥无效/被封，重试无意义，必须换 key
#   "transient" —— 500/503/网络错误/未知：与 key 无关的瞬时故障，
#                  原 key 退避重试（key 亲和）
_key_failure_kinds: dict[str, str] = {}


def _classify_failure(error) -> str:
    """Round 7: 把上游异常归类为 quota / dead / transient 三类。

    归类直接决定重试循环的换 key 策略（见 should_retry_same_key）：
    只有 quota 与 dead 让出 key；transient 保持 key 亲和。
    """
    status_code = _extract_status_code(error)
    if status_code == 429:
        return "quota"
    if status_code in (401, 403):
        return "dead"
    # 500/503、网络类（TransportError，无状态码）、未知异常均属瞬时。
    return "transient"


def get_key_failure_kind(api_key: str) -> str | None:
    """返回该 key 最近一次失败的类别（quota/dead/transient），无记录返回 None。"""
    return _key_failure_kinds.get(api_key)


def should_retry_same_key(api_key: str) -> bool:
    """Round 7: 该 key 失败后是否应该继续用**同一个 key** 重试。

    True  —— 最近失败是 transient（500/503/网络错误），或没有失败
             记录（如空响应路径不经过 handle_gemini_error）：按用户
             策略"只有配额耗尽才换 key"，继续用原 key。
    False —— 最近失败是 quota（429 配额耗尽）或 dead（401/403 密钥
             失效）：必须轮换到下一个 key。

    注意：跨请求共享"最后一次失败"的语义是安全的 —— 若另一个并发
    请求刚把该 key 打成 429，本请求读到 False 而轮换，行为恰好正确
    （该 key 确实已配额受限）。选 key 侧还会叠加冷却/RPM/日额度三
    重校验（见 api_key_selection.select_valid_api_keys 的 preferred
    阶段），不依赖本函数单点判断。
    """
    return _key_failure_kinds.get(api_key, "transient") == "transient"


def clear_key_failure_kind(api_key: str) -> None:
    """清除单个 key 的失败类别记录（成功恢复或运维重置时使用）。"""
    _key_failure_kinds.pop(api_key, None)


def reset_key_failure_kinds() -> None:
    """清空全部失败类别记录（测试/运维批量重置时使用）。"""
    _key_failure_kinds.clear()


def _extract_status_code(error) -> int | None:
    """Best-effort HTTP status extraction from an upstream exception."""
    response = getattr(error, "response", None)
    status_code = getattr(response, "status_code", None)
    if isinstance(status_code, int):
        return status_code
    # httpx.HTTPStatusError also exposes .request/.response; some
    # wrapped exceptions re-raise with the code embedded in args[0].
    if error.args and isinstance(error.args[0], int):
        return error.args[0]
    return None


def _is_network_error(error) -> bool:
    """True for transport-level failures with no HTTP status code.

    httpx.TimeoutException（含 ConnectTimeout/ReadTimeout/WriteTimeout）
    与 ConnectError 都是 httpx.TransportError 的子类 —— DNS 解析失败、
    TLS 握手失败、连接被重置等也归 TransportError。这些错误意味着
    "没能从上游得到任何 HTTP 响应"，_extract_status_code 对它们恒返
    回 None。

    Round 7（key 亲和重试）：网络类故障归入 transient —— 不冷却、
    不换 key，重试循环带退避继续用原 key。连接层故障与具体哪个 key
    无关（换 key 无法救 DNS/网络黑洞），保留在 _is_network_error 里
    仅为分类与日志用途。
    """
    return isinstance(error, httpx.TransportError)


def extract_retry_delay(response) -> float | None:
    """从 429 响应体解析上游指示的重试延迟（秒）。

    Gemini 的 429 响应体形如：
      {"error": {"code": 429, "details": [
          {"@type": "type.googleapis.com/google.rpc.RetryInfo",
           "retryDelay": "26s"},
          {"@type": "...QuotaFailure", "violations": [
              {"quotaMetric": "GenerateRequestsPerDayPerProjectPerModel"}]}],
        "message": "..."}}

    Round 6 之前冷却固定 60s，不看上游指示：
      * retryDelay=5s 的分钟级限流 → key 白白闲置 55s（吞吐损失）；
      * 日配额耗尽（retryDelay 通常很大）→ key 每分钟被拉起来重试
        一次，持续撞 429（浪费 RPM + 持续风控曝光）。
    现在优先采纳上游指示，并限制在 [5s, 3600s] 区间内防止异常值。
    """
    if response is None:
        return None
    try:
        body = response.json()
    except Exception:
        return None
    details = (((body or {}).get("error") or {}).get("details")) or []
    if not isinstance(details, list):
        return None
    for detail in details:
        if not isinstance(detail, dict):
            continue
        raw = detail.get("retryDelay")
        if not isinstance(raw, str) or not raw:
            continue
        raw = raw.strip().lower()
        try:
            if raw.endswith("ms"):
                seconds = float(raw[:-2]) / 1000.0
            elif raw.endswith("s"):
                seconds = float(raw[:-1])
            elif raw.endswith("m"):
                seconds = float(raw[:-1]) * 60.0
            elif raw.endswith("h"):
                seconds = float(raw[:-1]) * 3600.0
            else:
                seconds = float(raw)
        except ValueError:
            continue
        if seconds > 0:
            return min(max(seconds, 5.0), 3600.0)
    return None


def _safe_response_json(response) -> dict | None:
    if response is None:
        return None
    try:
        body = response.json()
        return body if isinstance(body, dict) else None
    except Exception:
        return None


def _extract_retry_delay_from_body(body: dict | None, response) -> float | None:
    if body is not None:
        err = body.get("error") or {}
        details = err.get("details") if isinstance(err, dict) else None
        if isinstance(details, list):
            for detail in details:
                if not isinstance(detail, dict):
                    continue
                raw = detail.get("retryDelay")
                if not isinstance(raw, str) or not raw:
                    continue
                raw = raw.strip().lower()
                try:
                    if raw.endswith("ms"):
                        seconds = float(raw[:-2]) / 1000.0
                    elif raw.endswith("s"):
                        seconds = float(raw[:-1])
                    elif raw.endswith("m"):
                        seconds = float(raw[:-1]) * 60.0
                    elif raw.endswith("h"):
                        seconds = float(raw[:-1]) * 3600.0
                    else:
                        seconds = float(raw)
                except ValueError:
                    continue
                if seconds > 0:
                    return min(max(seconds, 5.0), 3600.0)
    return extract_retry_delay(response)


def summarize_upstream_error(response, *, max_len: int = 400, parsed_body: dict | None = None) -> str:
    """从上游错误响应提取脱敏后的摘要（供日志使用）。"""
    if response is None:
        return ""
    body = parsed_body if parsed_body is not None else _safe_response_json(response)
    if not isinstance(body, dict):
        return ""
    err = body.get("error") or {}
    if not isinstance(err, dict):
        return ""
    parts = []
    msg = err.get("message")
    if isinstance(msg, str) and msg:
        parts.append(sanitize_string(msg))
    status = err.get("status")
    if isinstance(status, str) and status:
        parts.append(f"status={status}")
    for detail in err.get("details") or []:
        if not isinstance(detail, dict):
            continue
        quota = detail.get("quotaMetric") or detail.get("quotaId")
        if quota:
            parts.append(f"quota={quota}")
    summary = " | ".join(p for p in parts if p)
    if len(summary) > max_len:
        summary = summary[: max_len - 3] + "..."
    return summary


def schedule_key_cooldown(
    error,
    api_key: str,
    *,
    retry_delay: float | None = None,
    block_reason: str | None = None,
) -> None:
    """Fire-and-forget: place the failing key on cooldown per its failure kind."""
    if not api_key:
        return
    status_code = _extract_status_code(error)
    if status_code not in _COOLDOWN_ELIGIBLE_STATUS:
        return
    response = getattr(error, "response", None)
    if status_code == 429 and retry_delay is None:
        retry_delay = extract_retry_delay(response)
    if status_code in (401, 403) and block_reason is None:
        block_reason = summarize_upstream_error(response) or None
    try:
        loop = asyncio.get_running_loop()
    except RuntimeError:
        return

    async def _mark():
        try:
            from app.utils.api_key import mark_key_failure

            await mark_key_failure(
                api_key, status_code, cooldown_seconds=retry_delay, reason=block_reason
            )
        except Exception:  # pragma: no cover - defensive
            logger.debug("记录密钥失败状态时发生错误", exc_info=True)

    try:
        task = loop.create_task(_mark())
        _cooldown_tasks.add(task)
        task.add_done_callback(_cooldown_tasks.discard)
    except RuntimeError:  # pragma: no cover - loop shutting down
        pass


def _key_id(api_key: str) -> str:
    """Return a hash-based key identifier for logging."""
    if not api_key:
        return "key#unknown"
    return "key#" + str(hash(api_key) & 0xFFFFFF)


_API_KEY_PATTERN = re.compile(
    r"(AIza[A-Za-z0-9\-_]{35})|(AQ\.[A-Za-z0-9_-]{20,})"
)


def sanitize_string(text: str) -> str:
    """Redact suspected API keys embedded in upstream error strings."""
    def redact_key(match):
        key = match.group(1) or match.group(2)
        return f"key#{hash(key) & 0xFFFFFF:06x}"

    return _API_KEY_PATTERN.sub(redact_key, text)


def handle_gemini_error(error, current_api_key) -> str:
    """统一处理来自上游的错误，记录失败类别/冷却并返回脱敏后的客户端错误消息。"""
    if current_api_key:
        _key_failure_kinds[current_api_key] = _classify_failure(error)

    resp = error.response if isinstance(error, httpx.HTTPStatusError) else getattr(error, "response", None)
    status_code = getattr(resp, "status_code", None) if resp is not None else None
    parsed_body = _safe_response_json(resp) if resp is not None else None
    retry_delay = _extract_retry_delay_from_body(parsed_body, resp) if status_code == 429 else None
    summary = summarize_upstream_error(resp, parsed_body=parsed_body) if resp is not None else ""

    schedule_key_cooldown(
        error,
        current_api_key,
        retry_delay=retry_delay,
        block_reason=(summary or None) if status_code in (401, 403) else None,
    )

    sanitized_full_error_str = sanitize_string(str(error))
    key_for_log = _key_id(current_api_key)

    if isinstance(error, httpx.HTTPStatusError):
        log_extra = {"key": key_for_log, "status_code": status_code}

        if status_code == 400:
            if parsed_body is None:
                error_message = "400 请求参数错误：上游未返回有效 JSON"
                log("WARNING", error_message, extra=log_extra)
                return error_message
            if "error" in parsed_body and isinstance(parsed_body["error"], dict):
                if parsed_body["error"].get("code") == "invalid_argument":
                    error_message = "请求参数无效"
                    log("ERROR", f"{key_for_log} → 无效参数", extra=log_extra)
                    return error_message
                detail_message = sanitize_string(
                    parsed_body["error"].get("message", "Bad Request")
                )
                error_message = f"400 请求参数错误：{detail_message}"
                log("WARNING", error_message, extra=log_extra)
                return error_message
            error_message = "400 请求参数错误：上游响应结构异常"
            log("WARNING", error_message, extra=log_extra)
            return error_message

        elif status_code == 403:
            error_message = "访问被拒绝，请检查密钥权限和服务开通状态"
            log(
                "ERROR",
                f"{error_message}: {summary}" if summary else error_message,
                extra={"key": key_for_log, "status_code": status_code},
            )
            return error_message

        elif status_code == 429:
            error_message = "请求受限或配额已耗尽"
            delay_hint = f"，建议等待 {retry_delay:.0f} 秒后重试" if retry_delay else ""
            log(
                "WARNING",
                f"{error_message}{delay_hint}: {summary}" if summary else f"{error_message}{delay_hint}",
                extra=log_extra,
            )
            return error_message

        elif status_code == 500:
            error_message = "上游服务内部错误"
            log(
                "WARNING",
                f"{error_message}: {summary}" if summary else error_message,
                extra=log_extra,
            )
            return error_message

        elif status_code == 503:
            error_message = "上游服务暂时不可用"
            log(
                "WARNING",
                f"{error_message}: {summary}" if summary else error_message,
                extra=log_extra,
            )
            return error_message

        else:
            error_message = f"上游 HTTP 请求失败：状态码 {status_code}"
            summary = summarize_upstream_error(error.response)
            log(
                "WARNING",
                f"{error_message} - {summary or sanitized_full_error_str}",
                extra=log_extra,
            )
            return error_message

    elif isinstance(error, httpx.TimeoutException):
        error_message = "上游请求超时"
        log(
            "WARNING",
            f"{error_message}: {sanitized_full_error_str}",
            extra={"key": key_for_log},
        )
        return error_message

    elif isinstance(error, httpx.ConnectError):
        error_message = "连接上游服务失败"
        log(
            "WARNING",
            f"{error_message}: {sanitized_full_error_str}",
            extra={"key": key_for_log},
        )
        return error_message

    else:
        # 处理所有其他未知异常
        error_message = f"未预期错误：{sanitized_full_error_str}"
        log("ERROR", error_message, extra={"key": key_for_log})
        return error_message


def translate_error(message: str) -> str:
    """Translate well-known error fragments to client-facing messages.

    Returned messages intentionally avoid naming the upstream provider so
    that an API consumer can't trivially detect that this is a proxy.
    """
    lower = message.lower()
    if "quota exceeded" in lower:
        return "请求受限或配额已耗尽"
    if "invalid argument" in lower:
        return "请求参数无效"
    if "internal server error" in lower:
        return "上游服务内部错误"
    if "service unavailable" in lower:
        return "上游服务暂时不可用"
    return message
