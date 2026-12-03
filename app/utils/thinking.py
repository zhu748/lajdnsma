"""思考强度覆盖策略（最高思考强度 / 按模型指定等级）。

依据（2026-10 官方文档）：
  - ai.google.dev/gemini-api/docs/thinking（Interactions API 版）
  - firebase.google.com/docs/ai-logic/thinking（模型兼容表）

模型能力速查（与本项目模型列表对齐）：

  家族                | 参数风格          | 最高档位
  --------------------+-------------------+--------------------------
  Gemini 2.5 Pro      | thinkingBudget    | 32768（不可关闭，>=128）
  Gemini 2.5 Flash(-Lite) | thinkingBudget | 24576（0=关闭，-1=动态）
  Gemini 3.x          | thinkingLevel     | "high"（budget 仅向后兼容）
  Gemini 4.x (argon)  | thinkingLevel     | "high"（budget 会 400！）
  nano-banana-2/2.1/pro（3.x 图像） | thinkingLevel | "high"
  gemini-*-latest 别名 | thinkingLevel     | "high"（指向新世代）
  robotics-er         | thinkingLevel     | "high"（具身推理，支持等级）
  TTS / Embedding / Lyria / Transcribe / Gemma / Omni /
  deep-research / antigravity / computer-use / aqa / 2.0 及更早
                     | 不支持思考        | 静默跳过（不附加配置）

覆盖优先级（与产品需求一致）：
    按模型指定等级（MAX_THINKING_MODEL_LEVELS）
      > 全局最高档开关（MAX_THINKING）
      > 请求自带参数（原样透传）

返回约定（resolve_thinking_override）：
    None → 无覆盖，按请求原样透传；
    {}   → 生效「不附加任何 thinkingConfig」（走模型默认思考）；
    dict → 强制使用的 thinkingConfig（camelCase，Gemini REST 格式）。

sanitize_thinking_for_model（防呆净化，见函数注释）：
    等级制模型（3.x/4.x）的 payload 中出现 thinkingBudget 时就近
    换算为 thinkingLevel —— 无论 budget 来自代理合成（OpenAI
    reasoning_effort / Claude thinking.budget_tokens 换算）还是
    客户端直发，4.x 携带 budget 都注定 400。

ENABLE_THINKING 是总闸：关闭时本模块一律返回 None（完全不干预，
保持项目原有"不注入"行为），sanitize 亦不生效（完全透明代理）。
"""

import re

import app.config.settings as settings
from app.utils.logging import log

# ---------------------------------------------------------------------------
# 常量
# ---------------------------------------------------------------------------

_VALID_LEVELS = ("minimal", "low", "medium", "high")

# 等级 → 2.5 系列 budget 换算（全局单一定义，供 thinking.py 与 gemini.py 共享：
# low≈1024 / medium≈8192 / high=24576）。
REASONING_EFFORT_BUDGETS = {"low": 1024, "medium": 8192, "high": 24576}
_LEVEL_TO_BUDGET = REASONING_EFFORT_BUDGETS

# "关闭思考"的用户写法
_OFF_VALUES = ("off", "none", "disable", "disabled")

# "动态思考"（仅 2.5 系列：thinkingBudget=-1，上限固定 8192）
_DYNAMIC_VALUES = ("dynamic", "auto")

# 等级制模型上数字 budget 的就近换算区间（避免向 4.x 发 budget 造成 400）
_BUDGET_LEVEL_TIERS = ((2048, "low"), (10240, "medium"))

# 明确不支持思考配置的模型关键词（命中即静默跳过，不附加任何 thinkingConfig）：
#   - TTS / Embedding / Lyria / Transcribe：官方明确不支持思考；
#   - Gemma：开源系列不接受 thinkingConfig；
#   - Omni：实时音视频（Live 系），支持情况未明确，保守跳过；
#   - deep-research / antigravity / computer-use：代理类模型，
#     思考过程不受 generateContent 的 thinkingConfig 控制；
#   - imagen / veo：媒体生成模型，不适用。
_NON_THINKING_KEYWORDS = (
    "-tts",
    "embedding",
    "lyria",
    "transcribe",
    "deep-research",
    "antigravity",
    "computer-use",
    "gemma",
    "omni",
    "imagen",
    "veo",
)

# 无效指定的哨兵（区别于 None=透传 与 {}=不附加）
_INVALID = object()


# ---------------------------------------------------------------------------
# 模型家族判定
# ---------------------------------------------------------------------------

def _major_version(model_lower: str):
    """提取 gemini 主版本号（如 gemini-3.8-flash → 3）；无版本返回 None。"""
    m = re.search(r"gemini-(\d+)", model_lower)
    return int(m.group(1)) if m else None


def _model_family(model_lower: str):
    """判定模型所属思考参数家族。

    返回：
      "level"        — 3.x / 4.x / 新世代（等级制，绝不发送 budget）
      "budget-pro"   — 2.5 Pro（budget 上限 32768，不可关闭）
      "budget-flash" — 2.5 Flash / Flash-Lite（budget 上限 24576，0=关闭）
      None           — 不支持思考（或无法识别），静默跳过
    """
    for kw in _NON_THINKING_KEYWORDS:
        if kw in model_lower:
            return None

    if "nano-banana" in model_lower:
        if "nano-banana-pro" in model_lower or "nano-banana-2" in model_lower:
            return "level"
        return None

    if "robotics-er" in model_lower:
        return "level"

    major = _major_version(model_lower)

    if major is None:
        if model_lower.startswith("gemini-") and model_lower.endswith("-latest"):
            return "level"
        return None

    if major >= 3:
        return "level"

    if major == 2:
        if "gemini-2.5" not in model_lower or "-image" in model_lower:
            return None
        return "budget-pro" if "-pro" in model_lower else "budget-flash"

    return None


def _max_thinking_config(model_lower: str):
    """按模型家族返回「最高档位」thinkingConfig（camelCase）。"""
    family = _model_family(model_lower)
    if family == "level":
        return {"thinkingLevel": "high"}
    if family == "budget-pro":
        return {"thinkingBudget": 32768}
    if family == "budget-flash":
        return {"thinkingBudget": 24576}
    return {}


# ---------------------------------------------------------------------------
# 按模型指定的等级值 → thinkingConfig
# ---------------------------------------------------------------------------

def _level_spec_on_budget_family(family: str, level: str):
    """等级制写法应用到 2.5 budget 家族时的换算。"""
    if level == "minimal":
        return {"thinkingBudget": 128} if family == "budget-pro" else {"thinkingBudget": 0}
    if level == "high":
        return {"thinkingBudget": 32768} if family == "budget-pro" else {"thinkingBudget": 24576}
    return {"thinkingBudget": _LEVEL_TO_BUDGET[level]}


def _budget_spec_on_level_family(budget: int):
    """数字 budget 应用到等级制（3.x/4.x）家族时的就近换算。"""
    for threshold, level in _BUDGET_LEVEL_TIERS:
        if budget <= threshold:
            return {"thinkingLevel": level}
    return {"thinkingLevel": "high"}


def _apply_off_spec(family: str | None, model_lower: str):
    if family == "budget-flash":
        return {"thinkingBudget": 0}
    if family == "budget-pro":
        log("info", f"模型 {model_lower} 为 2.5 Pro，思考不可关闭，off/0 已按最低 budget=128 处理")
        return {"thinkingBudget": 128}
    if family == "level":
        log("info", f"模型 {model_lower} 为等级制（3.x/4.x），思考不可关闭，off/dynamic 已按模型默认处理")
        return {}
    log("warning", f"模型 {model_lower} 不支持思考参数，off 已忽略")
    return _INVALID


def _apply_dynamic_spec(family: str | None, model_lower: str, *, log_level: bool = False):
    if family in ("budget-pro", "budget-flash"):
        return {"thinkingBudget": -1}
    if family == "level":
        if log_level:
            log("info", f"模型 {model_lower} 为等级制（3.x/4.x），思考不可关闭，off/dynamic 已按模型默认处理")
        return {}
    return _INVALID


def _spec_to_config(model_lower: str, spec):
    """把用户指定的等级值转换为 thinkingConfig；无效值返回 _INVALID。"""
    family = _model_family(model_lower)

    if isinstance(spec, bool):
        log("warning", f"思考等级指定值无效（布尔值 {spec!r}）：模型 {model_lower}")
        return _INVALID

    if isinstance(spec, (int, float)) or (
        isinstance(spec, str) and spec.strip().lstrip("-").isdigit()
    ):
        budget = int(spec)
        if family is None:
            log("warning", f"模型 {model_lower} 不支持思考参数，指定值 {spec!r} 已忽略")
            return _INVALID
        if budget == -1:
            return _apply_dynamic_spec(family, model_lower, log_level=True)
        if budget == 0:
            return _apply_off_spec(family, model_lower)
        if family == "budget-pro":
            return {"thinkingBudget": max(128, min(budget, 32768))}
        if family == "budget-flash":
            return {"thinkingBudget": max(0, min(budget, 24576))}
        return _budget_spec_on_level_family(budget)

    if isinstance(spec, str):
        s = spec.strip().lower()
        if s in _OFF_VALUES:
            return _apply_off_spec(family, model_lower)
        if s in _DYNAMIC_VALUES:
            return _apply_dynamic_spec(family, model_lower)
        if s in _VALID_LEVELS:
            if family == "level":
                return {"thinkingLevel": s}
            if family in ("budget-pro", "budget-flash"):
                return _level_spec_on_budget_family(family, s)
            log("warning", f"模型 {model_lower} 不支持思考参数，等级 {s!r} 已忽略")
            return _INVALID
        log(
            "warning",
            f"思考等级指定值无效：{spec!r}（模型 {model_lower}），"
            f"支持 minimal/low/medium/high、off、dynamic 或数字",
        )
        return _INVALID

    log("warning", f"思考等级指定值类型无效：{spec!r}（模型 {model_lower}）")
    return _INVALID


def _lookup_model_spec(levels: dict, model_lower: str):
    """在映射表中查找模型指定：先精确匹配，再最长前缀匹配（大小写不敏感）。"""
    if not isinstance(levels, dict) or not levels:
        return None

    normalized = {}
    for key, value in levels.items():
        k = str(key).strip().lower()
        if k:
            normalized[k] = value

    if model_lower in normalized:
        return normalized[model_lower]

    best = ""
    for k in normalized:
        if model_lower.startswith(k) and len(k) > len(best):
            best = k
    return normalized.get(best) if best else None


# ---------------------------------------------------------------------------
# 对外接口
# ---------------------------------------------------------------------------

def resolve_thinking_override_with_source(model: str):
    """返回 `(override_config, source_label)` 供运行时观测记录决策来源。"""
    if not getattr(settings, "ENABLE_THINKING", True):
        return None, "总闸关闭"

    model_lower = (model or "").strip().lower()
    if not model_lower:
        return None, None

    spec = _lookup_model_spec(
        getattr(settings, "MAX_THINKING_MODEL_LEVELS", None), model_lower
    )
    if spec is not None:
        config = _spec_to_config(model_lower, spec)
        if config is not _INVALID:
            return config, "模型指定覆盖"

    if getattr(settings, "MAX_THINKING", False):
        if _model_family(model_lower) is None:
            return {}, "不支持思考"
        return _max_thinking_config(model_lower), "全局最高档"

    return None, None


def resolve_thinking_override(model: str):
    """计算某模型最终应强制使用的 thinkingConfig（camelCase）。"""
    override, _ = resolve_thinking_override_with_source(model)
    return override


def determine_thinking_source(
    model: str,
    final_thinking_config: dict | None,
    *,
    sanitized_budget: bool = False,
    suffix_policy: bool = False,
) -> str:
    """归纳最终发往上游的思考配置决策来源。"""
    if suffix_policy:
        return "后缀策略"
    override, override_source = resolve_thinking_override_with_source(model)
    if override_source == "总闸关闭":
        return "总闸关闭"
    if override_source == "不支持思考":
        return "不支持思考"
    if override is not None and override_source:
        return override_source
    if sanitized_budget:
        return "等级防呆换算"
    if final_thinking_config:
        return "请求透传"
    if model and _model_family(model.strip().lower()) is None:
        return "不支持思考"
    return "模型默认"


def _camel_to_snake(name: str) -> str:
    return re.sub(r"(?<!^)(?=[A-Z])", "_", name).lower()


def _apply_override_to_config(
    model: str,
    container: dict,
    config_key: str,
    *,
    snake_case: bool,
) -> None:
    override = resolve_thinking_override(model)
    if override is None:
        return

    if not override:
        container.pop(config_key, None)
        return

    merged = (
        {_camel_to_snake(k): v for k, v in override.items()}
        if snake_case
        else dict(override)
    )
    existing = container.get(config_key)
    if isinstance(existing, dict) and (
        existing.get("includeThoughts") or existing.get("include_thoughts")
    ):
        merged["include_thoughts" if snake_case else "includeThoughts"] = True
    container[config_key] = merged


def apply_thinking_override(model: str, data: dict) -> None:
    """在最终 Gemini REST payload 上应用思考覆盖（原地修改，camelCase）。"""
    if not isinstance(data, dict):
        return
    override = resolve_thinking_override(model)
    if override is None:
        return

    gen_config = data.get("generationConfig")
    if not isinstance(gen_config, dict):
        gen_config = {}
    had_thinking = "thinkingConfig" in gen_config
    _apply_override_to_config(model, gen_config, "thinkingConfig", snake_case=False)
    if override or had_thinking:
        data["generationConfig"] = gen_config


def sanitize_thinking_for_model(model: str, data: dict) -> bool:
    """等级制模型（3.x/4.x）防呆净化：thinkingBudget → thinkingLevel。

    返回 True 表示本次调用将 thinkingBudget 换算成了 thinkingLevel，供观测层记录决策来源。
    """
    if not getattr(settings, "ENABLE_THINKING", True) or not isinstance(data, dict):
        return False

    if _model_family((model or "").strip().lower()) != "level":
        return False

    gen_config = data.get("generationConfig")
    if not isinstance(gen_config, dict):
        return False
    tc = gen_config.get("thinkingConfig")
    if not isinstance(tc, dict) or "thinkingBudget" not in tc:
        return False

    converted_to_level = False
    budget = tc.pop("thinkingBudget")
    if isinstance(budget, bool) or not isinstance(budget, (int, float)):
        log("warning", f"模型 {model} 为等级制，已丢弃非法 thinkingBudget={budget!r}")
    elif budget <= 0:
        log(
            "info",
            f"模型 {model} 为等级制（3.x/4.x），思考不可关闭，"
            f"thinkingBudget={int(budget)} 已按模型默认处理",
        )
    elif "thinkingLevel" in tc:
        log(
            "info",
            f"模型 {model} 已显式指定 thinkingLevel={tc['thinkingLevel']!r}，"
            f"已丢弃兼容性 thinkingBudget={int(budget)}",
        )
    else:
        converted = _budget_spec_on_level_family(int(budget))
        level = converted["thinkingLevel"]
        tc.update(converted)
        converted_to_level = True
        log(
            "info",
            f"模型 {model} 为等级制（3.x/4.x），thinkingBudget={int(budget)} "
            f"已就近换算为 thinkingLevel={level}",
        )

    if not tc:
        gen_config.pop("thinkingConfig", None)
    else:
        gen_config["thinkingConfig"] = tc
    return converted_to_level


def apply_thinking_override_genai(model: str, generation_config: dict) -> None:
    """在 Vertex（google-genai SDK）generation_config 上应用思考覆盖（snake_case）。"""
    if not isinstance(generation_config, dict):
        return
    _apply_override_to_config(model, generation_config, "thinking_config", snake_case=True)


def sanitize_thinking_genai(model: str, generation_config: dict) -> bool:
    """Apply the same model-specific budget conversion to the native SDK path."""
    thinking = generation_config.get("thinking_config")
    if not isinstance(thinking, dict):
        return False
    aliases = {
        "thinking_budget": "thinkingBudget",
        "thinking_level": "thinkingLevel",
        "include_thoughts": "includeThoughts",
    }
    wire = {
        "generationConfig": {
            "thinkingConfig": {aliases.get(k, k): v for k, v in thinking.items()}
        }
    }
    converted = sanitize_thinking_for_model(model, wire)
    normalized = wire["generationConfig"].get("thinkingConfig")
    if normalized:
        generation_config["thinking_config"] = {
            _camel_to_snake(k): v for k, v in normalized.items()
        }
    else:
        generation_config.pop("thinking_config", None)
    return converted
