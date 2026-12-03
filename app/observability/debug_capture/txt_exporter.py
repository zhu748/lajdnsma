"""将完整 JSON 调试抓包渲染为便于直接阅读的纯文本（零截断、保留真实换行）。"""
from __future__ import annotations

import json
import pathlib

_RULE = "=" * 80


def _format_param_summary(summary: dict) -> str:
    req_params = summary.get("request_params") or {}
    eff_think = req_params.get("effective_thinking") or {}
    think_str = summary.get("thinking_label") or req_params.get("thinking_label") or "未指定"
    if eff_think.get("source"):
        think_str = f"{think_str} ({eff_think['source']})"
    max_out_val = (
        summary.get("max_output_tokens")
        if summary.get("max_output_tokens") is not None
        else req_params.get("max_output_tokens")
    )
    max_out_str = str(max_out_val) if max_out_val is not None else "未限制"
    parts = [f"思考={think_str}", f"最大输出={max_out_str}"]
    if req_params.get("temperature") is not None:
        parts.append(f"温度={req_params['temperature']}")
    if req_params.get("top_p") is not None:
        parts.append(f"topP={req_params['top_p']}")
    if req_params.get("tools_count"):
        parts.append(f"工具声明={req_params['tools_count']}")
    if req_params.get("search_enabled"):
        parts.append("联网搜索=开")
    if req_params.get("prefill_fixed"):
        parts.append("Prefill补丁=已应用")
    return " | ".join(parts)


def format_record_as_txt(path: pathlib.Path) -> str:
    """将完整 JSON 调试抓包渲染为纯文本报告。"""
    doc = json.loads(path.read_text(encoding="utf-8"))
    summary = doc.get("summary") or {}
    model_resp = doc.get("model_response") or {}
    attempts = doc.get("upstream_attempts") or []
    client_req = doc.get("client_request") or {}
    client_resp = doc.get("client_response") or {}

    lines = [
        _RULE,
        "Hajimi 调试抓包报告（完整未截断）",
        _RULE,
        f"请求编号: {summary.get('request_id', '')}",
        f"捕获时间: {summary.get('captured_at', '')}",
        f"结束时间: {summary.get('ended_at', '')}",
        f"耗时(ms): {summary.get('duration_ms', '')}",
        f"接口路径: {summary.get('method', '')} {summary.get('path', '')} ({summary.get('protocol', '')})",
        f"路由后端: {summary.get('backend', '')} | 来源: {summary.get('source', '')} | 类型: {summary.get('request_type', '')}",
        f"模型名称: 请求={summary.get('requested_model', '') or '(原生)'} -> 实际={summary.get('model', '')}",
        f"生成参数: {_format_param_summary(summary)}",
        f"结果状态: {summary.get('outcome', '')} | HTTP {summary.get('status_code', '')} | 结束原因: {summary.get('finish_reason', '')}",
        f"尝试次数: {summary.get('attempt_count', 0)}",
        f"Token用量: {json.dumps(summary.get('usage'), ensure_ascii=False)}",
        "",
        _RULE,
        "一、模型具体回复（未截断）",
        _RULE,
    ]
    if model_resp.get("reasoning"):
        lines.extend([
            f"--- 思考过程（共 {len(model_resp['reasoning'])} 字符） ---",
            model_resp["reasoning"],
            "",
        ])
    lines.extend([
        f"--- 回复正文（共 {len(model_resp.get('text') or '')} 字符） ---",
        model_resp.get("text") or "(无文本正文)",
        "",
    ])
    if model_resp.get("tool_calls"):
        lines.extend([
            f"--- 工具调用（共 {len(model_resp['tool_calls'])} 项） ---",
            json.dumps(model_resp["tool_calls"], ensure_ascii=False, indent=2),
            "",
        ])

    lines.extend([
        _RULE,
        f"二、上游收到的具体请求与原始响应（共 {len(attempts)} 次尝试，未截断）",
        _RULE,
    ])
    if not attempts:
        lines.append("(本次请求未发起上游调用，例如命中缓存或参数校验拦截)")
        lines.append("")
    for idx, att in enumerate(attempts, start=1):
        req = att.get("request") or {}
        resp = att.get("response") or {}
        lines.extend([
            f"---------------- 上游尝试 #{idx} ({att.get('attempt_id', '')}) ----------------",
            f"后端: {att.get('backend', '')} | 模型: {att.get('model', '')} | 密钥: {att.get('key', '')} | 流式: {att.get('streaming', False)}",
            f"结果: {att.get('outcome', '')} | HTTP {att.get('status_code', '')} | 耗时(ms): {att.get('duration_ms', '')}",
        ])
        if att.get("reason"):
            lines.append(f"原因: {att['reason']}")
        if att.get("error"):
            lines.append(f"异常: {att['error']}")
        lines.extend([
            "",
            "[上游收到的具体请求]",
            f"Method: {req.get('method', '')}",
            f"URL: {req.get('url', '')}",
            f"Headers: {json.dumps(req.get('headers') or {}, ensure_ascii=False, indent=2)}",
            "Body:",
            json.dumps(req.get("body"), ensure_ascii=False, indent=2),
            "",
            "[上游原始响应]",
            f"Status: {resp.get('status_code', '')}",
            f"Headers: {json.dumps(resp.get('headers') or {}, ensure_ascii=False, indent=2)}",
        ])
        if resp.get("reasoning"):
            lines.extend(["[上游思考正文]", resp["reasoning"], ""])
        if resp.get("text"):
            lines.extend(["[上游回复正文]", resp["text"], ""])
        if resp.get("tool_calls"):
            lines.extend(["[上游工具调用]", json.dumps(resp["tool_calls"], ensure_ascii=False, indent=2), ""])
        if resp.get("raw_error_body") is not None:
            lines.extend(["[上游错误响应原文]", str(resp["raw_error_body"]), ""])
        if resp.get("raw_response") is not None:
            lines.extend([
                "[上游原始响应 JSON]",
                json.dumps(resp["raw_response"], ensure_ascii=False, indent=2),
                "",
            ])
        if resp.get("raw_chunks"):
            lines.extend([
                f"[上游流式原始分片（共 {len(resp['raw_chunks'])} 帧）]",
                json.dumps(resp["raw_chunks"], ensure_ascii=False, indent=2),
                "",
            ])

    lines.extend([
        _RULE,
        "三、客户端发往网关的原始请求（未截断）",
        _RULE,
        f"Headers: {json.dumps(client_req.get('headers') or {}, ensure_ascii=False, indent=2)}",
        "Body:",
        json.dumps(client_req.get("body"), ensure_ascii=False, indent=2)
        if client_req.get("body") is not None
        else (client_req.get("raw_body") or "(空)"),
        "",
        _RULE,
        "四、网关返回给客户端的完整响应（未截断）",
        _RULE,
        f"Status: {client_resp.get('status_code', '')} | Content-Type: {client_resp.get('media_type', '')}",
        "Raw Body:",
        client_resp.get("raw_body") or "(空)",
        "",
    ])
    return "\n".join(lines)
