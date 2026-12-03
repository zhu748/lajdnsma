"""settings.json 的原子持久化（显式白名单保存 / 类型校验加载 / 凭据隔离）。"""
import inspect
import json
import os
import pathlib
import threading

from app.config import settings
from app.config.schema import (
    EXCLUDED_SETTINGS,
    PERSISTABLE_SETTINGS,
    validate_persisted_value,
)
from app.utils.logging import log

# 序列化 settings.json 时的互斥锁，防止并发修改配置 / 密钥检测 / 维护任务交错写盘。
_save_lock = threading.Lock()


def _collect_persistable_settings() -> dict:
    """收集可持久化配置。

    受 schema 管理的真实 settings 模块严格使用 PERSISTABLE_SETTINGS 白名单，
    防止任何新增凭据或运行态对象意外落盘；旧单测注入的合成假模块回退到
    EXCLUDED_SETTINGS 排除表以保持兼容性。
    """
    settings_dict = {}
    if getattr(settings, "_SCHEMA_MANAGED", False):
        for name in sorted(PERSISTABLE_SETTINGS):
            if not hasattr(settings, name):
                continue
            value = getattr(settings, name)
            try:
                json.dumps({name: value})
                settings_dict[name] = value
            except (TypeError, OverflowError):
                continue
        return settings_dict

    for name, value in inspect.getmembers(settings):
        if (
            not name.startswith("_")
            and not inspect.isfunction(value)
            and not inspect.ismodule(value)
            and not inspect.isclass(value)
            and name not in EXCLUDED_SETTINGS
        ):
            try:
                json.dumps({name: value})
                settings_dict[name] = value
            except (TypeError, OverflowError):
                continue
    return settings_dict


def save_settings():
    """将可持久化配置原子写入 STORAGE_DIR/settings.json。"""
    if not settings.ENABLE_STORAGE:
        return None

    storage_dir = pathlib.Path(settings.STORAGE_DIR)
    storage_dir.mkdir(parents=True, exist_ok=True)
    settings_file = storage_dir / "settings.json"
    settings_dict = _collect_persistable_settings()
    log("info", f"保存设置到JSON文件: {settings_file}")

    with _save_lock:
        tmp_file = storage_dir / "settings.json.tmp"
        try:
            with open(tmp_file, "w", encoding="utf-8") as f:
                json.dump(settings_dict, f, ensure_ascii=False, indent=4)
                f.flush()
                os.fsync(f.fileno())
            os.replace(tmp_file, settings_file)
        finally:
            if tmp_file.exists():
                try:
                    tmp_file.unlink()
                except OSError:
                    pass

    return settings_file


def load_settings():
    """从 JSON 文件中加载持久化设置并更新 settings 模块（跳过敏感/排除项并校验类型）。"""
    if not settings.ENABLE_STORAGE:
        return None

    storage_dir = pathlib.Path(settings.STORAGE_DIR)
    settings_file = storage_dir / "settings.json"
    if not settings_file.exists():
        return False

    try:
        with open(settings_file, "r", encoding="utf-8") as f:
            loaded_settings = json.load(f)
        if not isinstance(loaded_settings, dict):
            log("warning", "持久化设置文件格式无效，已跳过加载")
            return False

        strict_whitelist = bool(getattr(settings, "_SCHEMA_MANAGED", False))
        for name, value in loaded_settings.items():
            if not hasattr(settings, name) or name in EXCLUDED_SETTINGS:
                continue
            if strict_whitelist and name not in PERSISTABLE_SETTINGS:
                continue
            ok, normalized = validate_persisted_value(name, value)
            if not ok:
                log("warning", f"忽略类型或范围无效的持久化配置项: {name}")
                continue
            setattr(settings, name, normalized)

        log("info", "加载设置成功")
        return True
    except Exception as e:
        log("error", f"加载设置时出错: {e}")
        return False
