"""配置层门面：settings + safety + persistence。"""
import app.config.settings as settings
from app.config.persistence import load_settings, save_settings
from app.config.safety import (
    SAFETY_MODE,
    SAFETY_SETTINGS,
    SAFETY_SETTINGS_G2,
    SAFETY_SETTINGS_G2_PERMISSIVE,
    SAFETY_SETTINGS_PERMISSIVE,
    get_safety_settings,
)

__all__ = [
    "SAFETY_MODE",
    "SAFETY_SETTINGS",
    "SAFETY_SETTINGS_G2",
    "SAFETY_SETTINGS_G2_PERMISSIVE",
    "SAFETY_SETTINGS_PERMISSIVE",
    "get_safety_settings",
    "load_settings",
    "save_settings",
    "settings",
]
