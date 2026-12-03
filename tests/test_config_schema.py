"""Tests for app.config.schema declarative parsers, persistence whitelist, and validation."""
from __future__ import annotations

import json
import sys


def _schema():
    # Use the preloaded pure-stdlib schema module from conftest without binding
    # `app.config` at pytest collection time.
    return sys.modules["app.config.schema"]


def test_env_parsers_handle_malformed_and_bounded_values(monkeypatch):
    schema = _schema()
    monkeypatch.setenv("TEST_INT_BAD", "not-an-int")
    assert schema.env_int("TEST_INT_BAD", 42) == 42

    monkeypatch.setenv("TEST_INT_LOW", "-5")
    assert schema.env_int("TEST_INT_LOW", 10, min_value=1, max_value=100) == 1

    monkeypatch.setenv("TEST_INT_HIGH", "999")
    assert schema.env_int("TEST_INT_HIGH", 10, min_value=1, max_value=100) == 100

    monkeypatch.setenv("TEST_FLOAT_NAN", "nan")
    assert schema.env_float("TEST_FLOAT_NAN", 1.5, min_value=0.1) == 1.5

    monkeypatch.setenv("TEST_FLOAT_INF", "inf")
    assert schema.env_float("TEST_FLOAT_INF", 2.0) == 2.0

    monkeypatch.setenv("TEST_FLOAT_CLAMP", "0.01")
    assert schema.env_float("TEST_FLOAT_CLAMP", 1.0, min_value=0.1) == 0.1

    monkeypatch.setenv("TEST_BOOL_YES", "YES")
    monkeypatch.setenv("TEST_BOOL_NO", "false")
    assert schema.env_bool("TEST_BOOL_YES", False) is True
    assert schema.env_bool("TEST_BOOL_NO", True) is False

    monkeypatch.setenv("TEST_STR", '  "hello"  ')
    assert schema.env_str("TEST_STR", strip_space=True, strip_quotes=True) == "hello"

    monkeypatch.setenv("TEST_CSV", " a , b , , c ")
    assert schema.env_csv_list("TEST_CSV") == ["a", "b", "c"]
    assert schema.env_csv_set("TEST_CSV", lower=True) == {"a", "b", "c"}

    monkeypatch.setenv("TEST_JSON_BAD", "{broken")
    assert schema.env_json_dict("TEST_JSON_BAD") == {}
    monkeypatch.setenv("TEST_JSON_LIST", "[1,2,3]")
    assert schema.env_json_dict("TEST_JSON_LIST") == {}
    monkeypatch.setenv("TEST_JSON_OK", '{"  foo ": "bar"}')
    assert schema.env_json_dict("TEST_JSON_OK", strip_keys=True) == {"foo": "bar"}


def test_persistable_whitelist_excludes_all_secrets_and_transient_fields():
    schema = _schema()
    for sensitive in (
        "PASSWORD",
        "WEB_PASSWORD",
        "GEMINI_API_KEYS",
        "GOOGLE_CREDENTIALS_JSON",
        "VERTEX_EXPRESS_API_KEY",
        "GITHUB_TOKEN",
        "ENABLE_STORAGE",
        "STORAGE_DIR",
        "api_call_stats",
    ):
        assert sensitive not in schema.PERSISTABLE_SETTINGS
        assert sensitive in schema.EXCLUDED_SETTINGS


def test_validate_persisted_value_rejects_corrupted_types_and_bounds():
    schema = _schema()
    assert schema.validate_persisted_value("DEBUG_MODE", True) == (True, True)
    assert schema.validate_persisted_value("DEBUG_MODE", "true") == (False, None)

    assert schema.validate_persisted_value("MAX_RETRY_NUM", 5) == (True, 5)
    assert schema.validate_persisted_value("MAX_RETRY_NUM", 0) == (False, None)
    assert schema.validate_persisted_value("MAX_RETRY_NUM", True) == (False, None)

    assert schema.validate_persisted_value("DEBUG_MAX_RECORDS", 100) == (True, 100)
    assert schema.validate_persisted_value("DEBUG_MAX_RECORDS", 999999) == (False, None)

    assert schema.validate_persisted_value("FAKE_STREAMING_INTERVAL", 0.5) == (True, 0.5)
    assert schema.validate_persisted_value("FAKE_STREAMING_INTERVAL", float("nan")) == (False, None)
    assert schema.validate_persisted_value("FAKE_STREAMING_INTERVAL", 0) == (False, None)

    # Secrets are never allowed back from persisted files.
    assert schema.validate_persisted_value("PASSWORD", "leaked") == (False, None)
    assert schema.validate_persisted_value("GITHUB_TOKEN", "ghp_123") == (False, None)


def test_persistence_whitelist_blocks_accidental_attributes_and_bad_json_values(tmp_path, monkeypatch):
    import app.config.persistence as persistence
    import app.config.settings as settings

    settings_file = tmp_path / "settings.json"
    monkeypatch.setattr(settings, "ENABLE_STORAGE", True)
    monkeypatch.setattr(settings, "STORAGE_DIR", str(tmp_path))
    monkeypatch.setattr(settings, "PASSWORD", "top-secret-password")
    monkeypatch.setattr(settings, "ACCIDENTAL_TEMP_ATTR", "should-not-persist", raising=False)

    assert persistence.save_settings() == settings_file
    saved = json.loads(settings_file.read_text(encoding="utf-8"))
    assert "PASSWORD" not in saved
    assert "ACCIDENTAL_TEMP_ATTR" not in saved
    assert "MAX_RETRY_NUM" in saved

    # Inject corrupted values and an excluded secret into settings.json, then load.
    saved["PASSWORD"] = "tampered"
    saved["MAX_RETRY_NUM"] = "not-a-number"
    saved["DEBUG_MODE"] = "yes"
    saved["MAX_REQUESTS_PER_MINUTE"] = 88
    settings_file.write_text(json.dumps(saved), encoding="utf-8")

    orig_retry = settings.MAX_RETRY_NUM
    orig_debug = settings.DEBUG_MODE
    orig_rpm = settings.MAX_REQUESTS_PER_MINUTE
    try:
        persistence.load_settings()
        assert settings.PASSWORD == "top-secret-password"
        assert settings.MAX_RETRY_NUM == orig_retry
        assert settings.DEBUG_MODE == orig_debug
        assert settings.MAX_REQUESTS_PER_MINUTE == 88
    finally:
        settings.MAX_REQUESTS_PER_MINUTE = orig_rpm
