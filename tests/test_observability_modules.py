"""Tests for unified app.observability modules (context, redaction, payload_inspector)."""
from __future__ import annotations

from app.observability.context import (
    current_request_report,
    current_upstream_attempt,
    get_current_attempt,
    get_current_request_report,
)
from app.observability.payload_inspector import extract_usage_tokens, inspect_payload
from app.observability.redaction import (
    format_key_hex_id,
    format_key_id,
    redact_log_text,
    sanitize_headers,
    sanitize_key_string,
    sanitize_url,
)


def test_observability_contextvars_roundtrip_and_reset():
    assert get_current_request_report() is None
    assert get_current_attempt() is None

    req_token = current_request_report.set({"id": "req-1"})
    att_token = current_upstream_attempt.set({"id": "att-1"})
    try:
        assert get_current_request_report() == {"id": "req-1"}
        assert get_current_attempt() == {"id": "att-1"}
    finally:
        current_upstream_attempt.reset(att_token)
        current_request_report.reset(req_token)

    assert get_current_request_report() is None
    assert get_current_attempt() is None


def test_redaction_covers_aiza_aq_github_headers_and_urls():
    classic_key = "AIzaSy" + "A" * 33
    new_key = "AQ." + "B" * 28
    gh_token = "ghp_" + "C" * 36

    assert format_key_id("").strip() == ""
    assert format_key_id(classic_key).startswith("key#")
    assert format_key_hex_id(None) == "key#unknown"
    assert len(format_key_hex_id(new_key)) == len("key#000000")

    sanitized_err = sanitize_key_string(f"bad key {classic_key} and {new_key}")
    assert classic_key not in sanitized_err
    assert new_key not in sanitized_err
    assert "key#" in sanitized_err

    redacted = redact_log_text(
        f"Authorization: Bearer sk-secret-123 key={classic_key} {new_key} {gh_token} "
        "-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----"
    )
    assert "sk-secret-123" not in redacted
    assert classic_key not in redacted
    assert new_key not in redacted
    assert gh_token not in redacted
    assert "BEGIN PRIVATE KEY" not in redacted

    headers = sanitize_headers({
        "Authorization": "Bearer secret",
        "x-goog-api-key": classic_key,
        "Content-Type": "application/json",
    })
    assert headers["Authorization"] == "[REDACTED]"
    assert headers["x-goog-api-key"] == "[REDACTED]"
    assert headers["Content-Type"] == "application/json"

    clean_url = sanitize_url(f"https://example.com/v1?key={classic_key}&alt=sse&token=abc")
    assert classic_key not in clean_url
    assert "alt=sse" in clean_url
    assert "token=%5BREDACTED%5D" in clean_url


def test_payload_inspector_extracts_gemini_openai_claude_and_responses():
    # Native Gemini usage sums output + thoughts into output_tokens
    native_tokens = extract_usage_tokens(
        {"promptTokenCount": 100, "candidatesTokenCount": 50, "thoughtsTokenCount": 25, "totalTokenCount": 175},
        native=True,
    )
    assert native_tokens == {
        "input_tokens": 100,
        "output_tokens": 75,
        "reasoning_tokens": 25,
        "total_tokens": 175,
    }

    gemini_obs = inspect_payload({
        "candidates": [
            {
                "index": 0,
                "finishReason": "STOP",
                "content": {
                    "parts": [
                        {"text": "thinking...", "thought": True},
                        {"text": "hello"},
                    ]
                },
            }
        ],
        "usageMetadata": {"promptTokenCount": 10, "candidatesTokenCount": 5, "totalTokenCount": 15},
    })
    assert gemini_obs.finish_reason == "STOP"
    assert gemini_obs.has_text is True
    assert gemini_obs.tokens["total_tokens"] == 15

    openai_obs = inspect_payload(
        {
            "model": "gemini-2.5-pro",
            "choices": [{"index": 0, "delta": {"content": "hi"}, "finish_reason": None}],
        },
        stream=True,
    )
    assert openai_obs.model == "gemini-2.5-pro"
    assert openai_obs.has_text is True

    claude_obs = inspect_payload({
        "type": "content_block_delta",
        "index": 0,
        "delta": {"type": "thinking_delta", "thinking": "step 1"},
    })
    assert claude_obs.has_meaningful_content is True
    assert claude_obs.has_text is False

    err_obs = inspect_payload({"type": "error", "error": {"message": "boom"}})
    assert err_obs.terminal_failure is True
