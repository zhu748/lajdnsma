"""settings.json 的原子持久化（保存 / 加载 / 凭据排除表）。"""
import json
import os
import inspect
import pathlib
import threading
from app.config import settings
from app.utils.logging import log

# 序列化 settings.json 时的互斥锁。save_settings 会在事件循环线程和
# 后台任务中被并发触发（改配置 / 密钥检测完成 / 每日维护），虽然单个
# 调用本身不 await，但 threading.Lock 成本极低且能防御任何线程上下文
# （例如未来从 executor 里调用）造成的交错写。
_save_lock = threading.Lock()

# 定义不应该被保存或加载的配置项
# Hardened: previously only PASSWORD/WEB_PASSWORD were excluded.  Added
# the upstream credential fields (GEMINI_API_KEYS, GOOGLE_CREDENTIALS_JSON,
# VERTEX_EXPRESS_API_KEY) so they don't get written to disk in plaintext
# when an operator enables ENABLE_STORAGE.
EXCLUDED_SETTINGS = [
    "STORAGE_DIR",
    "ENABLE_STORAGE",
    "BASE_DIR",
    "PASSWORD",
    "WEB_PASSWORD",
    "GEMINI_API_KEYS",
    "GOOGLE_CREDENTIALS_JSON",
    "VERTEX_EXPRESS_API_KEY",
    # GitHub Token 只用于比对上游分支，面板写入时落在独立的 0600 文件里
    # （见 app/utils/deploy_info.py），不允许混进 settings.json 的明文配置。
    "GITHUB_TOKEN",
    # Hardening: INVALID_API_KEYS previously was persisted to disk
    # in plaintext.  The list of failed/invalid Gemini API keys is
    # just as sensitive as the working key list — anyone with read
    # access to settings.json would gain the full set of keys ever
    # tried.  Keep it in-memory only.
    "INVALID_API_KEYS",
    "WHITELIST_MODELS",
    "BLOCKED_MODELS",
    "PUBLIC_MODE",
    "DASHBOARD_URL",
    "DEBUG_CAPTURE_DIR",
    "DASHBOARD_SESSION_TTL_DAYS",
    "ALLOWED_ORIGINS",
    "ALLOWED_ORIGINS_STR",
    "CREDENTIALS_DIR",
    "api_call_stats",
]


def save_settings():
    """
    将settings中所有的从os.environ.get获取的配置保存到JSON文件中，
    但排除特定的配置项
    """
    if settings.ENABLE_STORAGE:
        # 确保存储目录存在
        storage_dir = pathlib.Path(settings.STORAGE_DIR)
        storage_dir.mkdir(parents=True, exist_ok=True)

        # 设置JSON文件路径
        settings_file = storage_dir / "settings.json"

        # 获取settings模块中的所有变量
        settings_dict = {}
        for name, value in inspect.getmembers(settings):
            # 跳过内置和私有变量，以及函数/模块/类，以及排除列表中的配置项
            if (
                not name.startswith("_")
                and not inspect.isfunction(value)
                and not inspect.ismodule(value)
                and not inspect.isclass(value)
                and name not in EXCLUDED_SETTINGS
            ):
                # 尝试将可序列化的值添加到字典中
                try:
                    json.dumps({name: value})  # 测试是否可序列化
                    settings_dict[name] = value
                except (TypeError, OverflowError):
                    # 如果不可序列化，则跳过
                    continue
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
    """从 JSON 文件中加载持久化设置并更新 settings 模块（跳过敏感/排除项）。"""
    if settings.ENABLE_STORAGE:
        storage_dir = pathlib.Path(settings.STORAGE_DIR)
        settings_file = storage_dir / "settings.json"

        if not settings_file.exists():
            return False

        try:
            with open(settings_file, "r", encoding="utf-8") as f:
                loaded_settings = json.load(f)

            for name, value in loaded_settings.items():
                if hasattr(settings, name) and name not in EXCLUDED_SETTINGS:
                    setattr(settings, name, value)

            log("info", "加载设置成功")
            return True
        except Exception as e:
            log("error", f"加载设置时出错: {e}")
            return False
