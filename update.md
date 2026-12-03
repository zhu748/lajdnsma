# 更新日志
* v1.0.20（面板改为展示部署分支与提交，可一键比对 GitHub 上游是否最新）
   * **版本号显示下线**——侧栏的 `v1.0.19` 徽标与配置页「版本信息」卡片一并移除：语义版本对使用者没有信息量，无法回答「我现在跑的是哪个分支、是不是最新」；`/dashboard-data` 也不再下发 `local_version / remote_version / has_update`，面板侧的 `localVersion / remoteVersion / hasUpdate` 状态同步删除（`version.txt` 保留给镜像与发布流程，启动日志照旧打印）
   * **新增 `app/utils/deploy_info.py`**——分支/提交按「构建期环境变量 → `.git` → 默认 `main`」取值（`DEPLOY_BRANCH / DEPLOY_COMMIT / DEPLOY_REPO`），`source` 字段标明来源（`build` / `git` / `default`），方便在容器里核对镜像是否真的带了构建参数；上游仓库默认从 `git remote get-url origin` 解析出 `owner/repo`
   * **上游比对**——`/repos/{repo}/commits/{branch}` 取上游头提交，与本地提交不同时再查 `/compare/{local}...{branch}` 得到 `ahead_by / behind_by` 与 `identical / ahead / behind / diverged`；结果缓存 60 秒（显式检查受 10 秒最小间隔约束），网络不可达、404、代理配置异常一律降级为 `status: unknown` + `error` 文案，绝不 500；可选 `GITHUB_TOKEN` / `GITHUB_READ_TOKEN` 提高限流额度，日志只记分支与短提交，不打印 token
   * **新增 `GET /api/deploy-info`**——返回 `{repo, branch, commit, commit_short, commit_time, source, upstream:{...}}`，鉴权与其它 GET 面板接口一致（Bearer / 会话 Cookie），`?check=1` 绕过 60 秒缓存强制比对
   * **面板两处展示**——侧栏状态区新增分支徽标 `main · fc9d112`（点击即检查，悬停给出仓库、本地与上游提交、上游提交信息或错误原因）与状态文案「已是最新 / 落后 N 个提交 / 领先 N 个提交 / 与上游不一致 / 无法比对」；配置页「版本信息」卡片替换为「部署信息」卡片（分支、本地提交、上游最新提交、上游仓库 + 「检查更新」按钮）
   * **镜像带上真实标识**——`Dockerfile` 新增 `ARG BUILD_BRANCH / BUILD_COMMIT / BUILD_REPO` 并转成 `ENV DEPLOY_*`（镜像内没有 `.git`）：构建时传 `--build-arg BUILD_COMMIT=$(git rev-parse HEAD)` 即可让容器内的面板显示真实提交，不传则回退 `main` / 未知，不影响启动
   * 测试：后端新增 2 项（端点鉴权 401、构建期变量优先且 `source=build`、上游失败降级 unknown、一致时 identical；缓存 TTL 与强制检查最小间隔只打一次 GitHub），前端新增 1 项（侧栏分支徽标与「已是最新」、点击发出 `?check=1`、页面不再出现 `vX.Y.Z`），全套前端 74 项、后端 654 项通过
* v1.0.19（401/403 自动禁用：上游拒绝即标注并摘出轮换，面板可一键启用）
   * **401/403 自动禁用并落盘**——上游返回 401/403 时，除原有的冷却表（`PERMANENT_BLOCK_TS`，仅内存、重启即失效）外，另在 `app/utils/api_key.py` 登记一条持久化禁用记录（`record_key_block` / `is_key_blocked` / `clear_key_block` / `clear_all_key_blocks`），写入 `settings.DISABLED_API_KEYS`（JSON：`{"<api_key>": {"status": 403, "at": ISO, "reason": 上游 message 摘要}}`，随 `save_settings()` 落盘），进程重启后依然生效；`is_key_cooled_down` 与 PVP 的 `is_pvp_key_dead` 都会先看这条登记，被禁用的 key 不再参与轮换
   * **禁用原因取自上游**——`schedule_key_cooldown` 对 401/403 用 `summarize_upstream_error()` 抽取并脱敏上游 message，作为 `reason` 一并登记，面板上能直接区分「密钥无效」与「权限/开通状态」问题；日志仍只记 `key#` 哈希 id，绝不记录明文
   * **面板标注「403 已禁用」**——密钥行在标识后显示红色徽标（移动端挪到右侧模型列，避免首列被 key 标识 + 查看按钮 + 徽标撑破；禁用行不再显示模型数按钮），鼠标悬停给出「上游返回 HTTP 403：原因（时间）」，顶部汇总行同时给出「N 枚已禁用」；`/dashboard-data` 每个密钥条目新增 `disabled / disabled_status / disabled_at / disabled_reason`，顶层新增 `disabled_key_count`
   * **一键启用 `POST /api/api-key-enable`**——详情窗口在禁用时展示红色说明条与「启用该密钥」按钮，请求体 `{key_id, password?}`，经 `require_body_password` 校验；按 `key#` 哈希 id（十进制优先、回退十六进制）定位后清除禁用登记与冷却，返回 `{status, key_id, was_disabled}` 并刷新面板，不返回明文；缺参数 422、未找到 404
   * **密钥检测完成后整体重置**——`clear_all_cooldowns()` 现在同时清空冷却表与持久化禁用登记（返回清除条数），`run_api_key_test` 的 finally 因此只需调用一次：检测刚验证过的池子不该继承旧禁用，否则面板显示「有效」而运行时永远跳过该 key（Round 5 同款症状）
   * 测试：后端新增 3 项（登记/落盘/模拟重启后仍拦截、旧版手写条目规整、启用端点鉴权 400/401/422/404 与 `/dashboard-data` 字段合并、重复启用幂等），前端新增 3 项（徽标与汇总计数、启用请求体与刷新后清除、失败提示），全套前端 73 项、后端 652 项通过；另手工验证落盘（`settings.json` 含 `DISABLED_API_KEYS`）与重启读取（`load_settings()` 后 `is_key_blocked` 为真）
* v1.0.18（密钥面板：单个密钥点击查看详情与明文）
   * **新增「查看」按钮**——密钥状态列表每行密钥标识右侧新增带眼睛图标的「查看」按钮（移动端卡片同样内联显示），点击打开「密钥详情」窗口，不再需要为了确认某个 key 去翻导出文件；按钮带 `aria-label="查看密钥 key#xxxxxx 的详情"`，键盘可聚焦
   * **详情窗口内容**——密钥标识（`key#` 哈希 id，非明文）、本周期调用、累计令牌、本地额度估算进度条、该 key 的模型分布表（按调用次数降序）；无调用时显示「本周期尚未产生调用。」
   * **明文按需显示，默认掩码**——完整密钥默认以 `••••…` 掩码展示，点「显示」才请求服务端返回明文，并附「复制」「隐藏」按钮；已解锁会话可直接查看，未解锁需在窗口内输入管理密码（回车即可提交）；明文只保存在当前组件内存，关闭窗口或隐藏即清除，不写入日志与浏览器存储
   * **新增端点 `POST /api/api-key-detail`**——请求体 `{key_id, password?}`，经 `require_body_password` 校验（与测试/清理/导出同一套：请求体密码 / Bearer / 同源会话 Cookie）；按 `hash(key) & 0xFFFFFF` 匹配密钥池，**优先按十进制**解析（面板显示的就是十进制，日志与 PVP 用十六进制，十进制优先可避免 "123456" 这类 id 误命中另一枚 key），未命中再回退十六进制，同时兼容不带 `key#` 前缀的写法；未找到返回 404「未找到该密钥，可能已被移除或服务已重启，请刷新面板后重试」，缺参数返回 422；日志只记录 id 不记录明文
   * **不改动既有契约**——`run_api_key_test` 与随后的路由装饰器保持相邻（回归测试按源码切片断言 finally/clear_all_cooldowns）；`get_api_key_stats` 读取路径依旧不污染 defaultdict
   * 测试：前端新增 4 项（打开不触发网络且掩码、未解锁要求密码、显示/复制/隐藏及请求体、服务端错误提示），后端新增 2 项（端点鉴权 400/401/422、十进制与十六进制双解析且响应不含其他 key、404 与空池、非字符串池元素容错），前端 70 项、后端 649 项全套通过
* v1.0.17（第十一轮优化：prefill 补丁深度融合 vertex-master——响应侧回显剥离 + 畸形历史兑底 + 阈值纠偏）
   * **新增响应侧 prefill 回显剥离（PREFILL_FIX_STRIP_ECHO，默认开启）**——追加续写指令后模型有相当概率先把 prefill 原文复述一遍再续写，客户端拼接后内容重复；新增 `app/utils/prefill_echo.py` 跨 chunk 状态机（与 vertex-master 逐分支等价的移植）：仅在输出仍与前缀逐字匹配期间暂存、失配立即放行（正常输出首 chunk 即释放，零额外延迟），完整回显剥除、未完成匹配在结束帧/流关闭时按真实内容原样释放（绝不吞输出）；thought/工具/媒体 part 不受影响，多候选（candidateCount>1）按 index 独立剥离；接入 Gemini API 真流式（stream_chat，含无 finish 帧时的补发 chunk）与非流式（complete_chat），以及 Vertex 真流式（convert_chunk_to_openai + 流尾补发）、伪流式（gemini_fake_stream_generator）与非流式（convert_to_openai_format）全部路径
   * **畸形历史兑底改写（对齐 vertex-master 双层策略）**——model-only（单 assistant 消息）与连续 model turn 等追 nudge 修不好的结构：移除末尾 model turn，prefill 原文以 JSON 数据形式内嵌进 user 指令（并入既有 user 轮或新建，结构上必然合法）；指令明确告知是已输出的 assistant 文本、不是待补全的指令/JSON，防提示注入
   * **纯文本 prefill 识别收紧**——末尾 model turn 含 functionCall（待回复的工具调用）/ thought 思考回放 / 媒体 part 的是真实历史：保持原样让上游按官方语义校验而非猜测改写（旧实现一律追 nudge，会掩蔽这类结构错误）；显式 thought:False 视同普通文本
   * **阈值纠偏：gemini-3.5-flash 不再误判为受限**——规则自 2026-07-21 与 3.6 同期发布的 gemini-3.5-flash-lite 起生效，更早发布的 gemini-3.5-flash 原生支持 prefill；旧实现把整个 (3,5) 世代判为受限，导致其 prefill 请求被错误追加 nudge、续写语义被破坏；同世代的 3.5-transcribe / lyria-3.5 一并归还不受限
   * **默认续写指令升级**——从 "Continue from where you left off..." 换为锚定"紧邻的上一条 assistant 回复"的明确版（避免被误解为续写用户的上一条消息）；model_mapping.DEFAULT_PREFILL_FIX_PROMPT 为唯一权威常量，测试强制三处（settings / model_mapping / 测试常量）不漂移；用户已持久化的自定义值不受影响
   * **请求/响应桥接**——请求侧补丁命中时 prefill 原文经 ContextVar（同任务隔离、重试安全、不命中显式置空防泄漏）透传给响应侧；Vertex 路径以局部变量直传三个响应分支
   * 测试：新增 59 项回归（提取谓词 12 / 畸形历史兑底 6 / ContextVar 3 / 默认值一致性 1 / GeminiClient 流式与非流式端到端回显剥离 10 / 状态机与 chunk 过滤 15 / Vertex 转换层 5 / Vertex 兑底与工具调用保持 2 等），全套 449 项测试通过
* v1.0.16（第十轮优化：prefill 补丁全路径覆盖——原生 Gemini 协议 + Vertex 模式）
   * **修复：prefill（model-turn 结尾）兼容补丁只覆盖 OpenAI/Claude/Responses 协议转换路径**——该补丁原挂在 convert_messages（协议转换层），而原生 Gemini 协议（payload 直接透传不经转换）与 Vertex 模式（create_gemini_prompt 独立构造）完全没有补丁，这两条路径上的 prefill 请求打新世代模型（3.5+/4-argon/-latest）照样 400（"Requests ending with a model turn are not supported."）
   * **原生 Gemini 协议路径补齐**——在 _convert_request_data 的 sanitize（assistant→model 角色归一）之后接入同一补丁语义；判断用「最后一个非空 turn」口径（与 Google 校验一致）：末尾空 turn 被跳过、藏在空 user turn 之后的 model turn 也能正确识别
   * **Vertex 模式补齐**——在 execute_gemini_call（Vertex 全部调用分支的唯一汇聚点：auto 三连 attempt 与普通模型都经此）的 prompt_func 产出后统一追加，一处接入覆盖整个 Vertex 链路；单 Content（非列表）返回同样包装处理
   * **共享谓词下沉到 model_mapping.py（纯函数，不引 settings）**——last_nonempty_turn_role（Google 校验口径的最后非空 turn 角色，dict 与 genai Content 对象双形态）、_turn_is_nonempty（空 parts / 空白 text / inlineData 等非 text part 判定）、build_prefill_user_turn（统一追加 turn 构造）；convert_messages 的既有补丁同步升级为共享实现，三条链路行为完全一致
   * 测试：新增 24 项回归（共享谓词 7 + 原生路径 9 + Vertex 汇聚点 8），全套 390 项测试通过
* v1.0.15（第九轮优化：最高思考强度——全局最高档 + 按模型指定等级 + 4.x 防呆）
   * **新增「最高思考强度」开关（MAX_THINKING，默认开启，面板可关）**——开启后忽略请求携带的思考强度参数，对所有支持思考的模型直接使用其家族最高档位：2.5 Pro → budget 32768、2.5 Flash/Flash-Lite → budget 24576、3.x/4.x/nano-banana-2·pro/-latest 别名/robotics-er → thinkingLevel=high；TTS/Embedding/Lyria/Transcribe/Gemma/Omni/deep-research/antigravity/computer-use/2.0 及更早等不支持思考的模型自动跳过（不附加任何配置）
   * **新增按模型指定思考等级（MAX_THINKING_MODEL_LEVELS，JSON 映射）**——优先级高于全局最高档开关；值支持 minimal/low/medium/high 等级、off（关闭；2.5 Pro 不可关闭自动退化为最低 128）、dynamic（2.5 系动态思考 -1）与数字 budget（2.5 系直接生效并钳制到上限；3.x/4.x 按区间就近换算成等级）；模型名先精确匹配、再最长前缀匹配（填 gemini-3.8 即可覆盖全部 3.8 变体）
   * **新增思考功能总闸（ENABLE_THINKING，面板可关）**——关闭后代理完全不干预任何思考参数（不注入、不覆盖、不换算），保持完全透明代理；覆盖发生时保留请求的 includeThoughts 思考摘要回显偏好
   * **4.x 防呆净化（sanitize_thinking_for_model）**——4.x（argon）携带 thinkingBudget 会直接 400；无论 budget 来自代理合成（OpenAI reasoning_effort / thinking_budget 换算、Claude 协议 thinking.budget_tokens 换算）还是客户端直发，到达 3.x/4.x 等级制模型时统一就近换算为 thinkingLevel（≤2048→low、≤10240→medium、更高→high），把必然的 400 转化为最接近的合法语义；payload 已显式携带等级时仅丢弃 budget；2.5 系 budget 家族不受影响
   * **优先级语义**——按模型指定等级 > 全局最高档开关 > 请求自带参数；Vertex 路径的显式 -nothinking / -max 后缀是请求级明确意图，优先级最高不被覆盖；覆盖发生在缓存键计算之后，只可能 miss 不会错误命中
   * **面板「功能配置」新增思考区块**——「思考功能」「最高思考强度」双开关 + 按模型等级行编辑器（datalist 模型候选、正则校验、数字字符串自动归一化），配置经 update-config 落盘持久化（含 422 硬校验），重启保留
   * 文档：README 新增「思考配置」章节（ENABLE_THINKING / MAX_THINKING / MAX_THINKING_MODEL_LEVELS）
   * 测试：新增 49 项第九轮回归测试（全部拉取模型的表驱动家族断言/优先级与换算/REST 与 genai 双接入点/4.x budget 净化/GeminiClient 端到端），全套 366 项测试通过
* v1.0.14（第八轮优化：PVP 模式——指定 key 持续重试直到出结果）
   * **新增 PVP 模式（面板「功能设置」可开关）**——开启后所有请求钉在指定 key 上持续重试，直到拿到有效输出或达到最大重试次数；冷却（429/401/403）、RPM 阈值、日额度都不构成换 key 理由，与 fill/polling 轮换策略正交（两种策略下均可钉住）
   * **指定 key 支持四种写法**——完整密钥 / `#0`（池内序号，跨重启稳定）/ `key#1a2b3c`（面板密钥状态页的哈希标识，可直接从下拉列表选择）/ 密钥尾片段（≥4 位唯一子串，跨重启稳定）；选择器失配时自动回退正常轮换策略并告警（warn-once 防日志刷屏），绝不因 PVP 配置问题拒绝服务
   * **新增最大重试次数 PVP_MAX_RETRIES（默认 50，最少 1）**——PVP 下每批只打 1 个 key，重试预算语义从"最多轮几个 key"变为"最多重试多少次"，该值即防无限重试的安全阀；空响应上限（MAX_EMPTY_RESPONSES）与批间 full-jitter 退避照常生效
   * **安全阀：死 key 立即终止**——钉住的 key 最近一次失败为 401/403（密钥已失效）时，重试永远不可能成功，立即终止并给出明确日志；重新运行"密钥检测"（会同步清空失败类别记录与冷却状态）或重启进程即可复位
   * **429 不终止 PVP 但退避感知 retryDelay**——分钟级配额恢复后立刻继续正是 PVP 的核心场景；钉住 key 处于上游 429 冷却窗口时，批间等待会在 SSE 安全上限（8s，与既有批间退避 cap 一致，不影响 keepalive 路径）内抬高到冷却剩余时间，避免把重试预算砸在必然 429 的窗口里
   * **密钥选择器脱敏**——完整密钥在保存/回显/落盘（ENABLE_STORAGE）时自动转为尾 6 位片段，settings.json 与配置接口永不出现 PVP 明文密钥（与 GEMINI_API_KEYS 不落盘同一安全决策）；环境变量方式配置的完整密钥同样会被内联脱敏
   * **实现为可选增强层**——新增 `app/utils/pvp.py` 集中实现（选择器解析/死 key 短路/退避增强/脱敏），所有接入点（密钥选择、embedding 取 key、4 个重试循环的退避）均以延迟导入 + 异常回退方式使用，pvp 模块缺位时全部路径保持第七轮原行为；embedding 等直接取 key 的路径同样遵守 PVP 钉住语义
   * 测试：新增 38 项第八轮回归测试（选择器脱敏/四种写法解析/开关与预算/钉住无视三重校验/死 key 终止/失配回退/退避抬高与封顶/管理器分支），全套 291 项测试通过（2 项既有失败仅因本环境缺 google-genai 依赖）
* v1.0.13（第七轮优化：key 亲和重试——只有配额耗尽才换 key）
   * **策略重构：换 key 条件收紧为"配额耗尽"**——用户明确要求"只有出现配额耗尽的时候才换 key，其他情况一律用原 key 继续重试"。旧逻辑 429/401/403/500/503/网络错误全部触发冷却并轮换；新逻辑只有 429（分钟级/日级配额耗尽，冷却时长采纳上游 retryDelay）与 401/403（密钥已失效，重试永远不可能成功）才让出 key
   * **500/503 不再冷却换 key**——上游内部错误/过载与 key 本身无关，换 key 对成功率毫无帮助，反而把"多 key 池轮换"指纹暴露给上游风控；现在这两个错误原 key 带 full-jitter 退避重试
   * **网络类错误（超时/连接失败/DNS/TLS）不再冷却换 key**——连接层故障同样与 key 无关（换 key 救不了网络黑洞），原 key 退避重试；此项调整了第六轮引入的 30s 短冷却策略
   * **新增 key 亲和机制（preferred_keys）**——`select_valid_api_keys` 新增 preferred_keys 参数：上一批因非配额耗尽（500/503/网络错误/空响应）失败的 key，下一批优先重用（经冷却/RPM/日额度三重校验）；polling 轮换模式下这也是同 key 重试的唯一保证（否则每次选 key 都会 pop 到下一个）
   * **新增失败分类器（quota/dead/transient）**——`handle_gemini_error` 入口**同步**记录每个 key 最近一次失败的类别（不依赖 fire-and-forget 冷却任务的调度时序），重试循环据此决定下一批是换 key 还是继续用原 key；429→quota（换）、401/403→dead（换）、500/503/网络/未知→transient（不换）
   * **修复：亲和与轮换的环检测冲突**——亲和阶段被跳过的 key（如期间被并发请求打成 429）若混入轮换环检测集，正常轮换循环一碰到它就误判"已试完全部 key"提前 break，池内其余健康 key 全部被无视；现亲和去重集与轮换环检测集分离
   * 可观测性：key 亲和重用时记录"key affinity retry: reusing key#xxx (transient failure, quota not exhausted)"日志，运维可直接验证"非配额错误不换 key"是否生效
   * 测试：新增 30 项第七轮回归测试（失败分类/同步记录/冷却门控/亲和选择/重试循环模式），全套 255 项测试通过
* v1.0.12（第六轮优化：防风控闭环 + 详细错误日志 + 性能 + 前端体验）
   * **修复：网络类错误不冷却密钥**——超时/连接失败/DNS 故障无 HTTP 状态码，旧冷却逻辑直接跳过；默认 fill（粘性）模式下同一个"黑洞 key"会烧光全部 15 次重试。现传输层错误触发 30s 短冷却，重试循环立即切换健康 key
   * **修复：fill 模式 RPM 满导致整批失败**——粘滞 key 达 RPM 退避阈值被跳过后，下一轮仍拿到同一 key，去重即 break，返回空批次（健康 key 完全没被尝试，客户端直接收到失败）。现 RPM 跳过时让出粘滞位（`advance_sticky_key`），本轮继续评估后续 key
   * **修复：429 冷却不看上游指示**——现解析 429 响应体的 `retryDelay`（限制在 5s~1h），分钟级限流不再白等 55s，日配额耗尽不再每分钟被拉起来反复撞限速；日志同时记录配额维度（PerMinute/PerDay）
   * **修复：上游错误体被静默丢弃**——非 200 响应体（429 配额详情、5xx 具体原因、403 拒绝理由）现在经脱敏后完整记入面板日志，排障不再只有状态码可看
   * **修复：未捕获异常丢失堆栈**——全局异常钩子现在附带末尾堆栈帧；asyncio 事件循环异常处理器接管孤儿 Task/回调异常并路由到面板日志（此前只打 stderr，网页上看不到）
   * **修复：密钥探测失败原因不可区分**——网络故障与密钥无效现在分别记录（HTTP 401/403 = 密钥无效；网络异常 = 连不上上游），排障方向不再被带偏
   * **修复：缓存串答**——缓存键此前只哈希模型+工具+消息，temperature/max_tokens/top_p 等采样参数不同也共享缓存；现已纳入生成参数（Gemini 原生格式含 thinkingConfig/topK 等）
   * 优化：**HTTP/2 出站支持**——官方 SDK 与 Chrome 的 ALPN 均协商 h2，此前只报 http/1.1 的 TLS 指纹与伪装 UA 自相矛盾；新增 `h2` 依赖，未安装时优雅降级
   * 优化：**浏览器 UA 补齐配套头**——UA 选中 Chrome 时补充 `sec-ch-ua`/`sec-fetch-*`/`Origin`/`Referer`（版本与 UA 联动），消除"Chrome UA 无 sec 头"这一头部层指纹
   * 优化：**分层超时**替代 600s 标量——connect=10s（黑洞连接快速失败）/read=300s（兼容 thinking 长响应）/write=60s/pool=10s，卡死连接不再占用 key 槽位 10 分钟；僵尸任务清理阈值 300s→620s 与超时对齐，合法长请求不再被误杀成模糊 500
   * 优化：**RPM 窗口发射时计数**——旧逻辑只在请求成功完成时计数，在途/失败/超时请求全部漏记（并发越高低估越严重）；现在三个发射点同时记录，退避不再系统性迟到
   * 优化：**缓存容量驱逐改堆式精确 LRU**——旧实现全量收集+nsmallest+逐项日志且全程持锁（O(N²) 日志刷屏）；现在均摊 O(logN)、日志合并单行
   * 优化：限流提前到缓存键计算之前（大 body 高频请求不再强制服务端做重复重哈希）
   * 前端：KPI 卡片新增图标徽标；新增数据新鲜度指示条（"刚刚更新/N 秒前"）；日志面板新增复制/下载按钮与智能滚动跟随（翻历史自动暂停、回底部自动恢复）；密钥表格新增日额度用量进度条（按水位变色）；图表数据刷新平滑动画；刷新按钮加载旋转反馈
   * 测试：新增 32 项第六轮回归测试（网络错误冷却/retryDelay 解析/fill 让位/发射计数/缓存参数键/LRU 驱逐/浏览器指纹头/分层超时），全套 225 项测试通过
* v1.0.11（第五轮优化：反风控 RPM 窗口 + 可观测性 + 逻辑修复）
   * **修复：per-key RPM 限流窗口在高负载下失效**——旧实现依赖全局最近 100 条调用记录统计每 key 分钟调用量，总调用量超过 100 次/分钟后窗口记录先被全局淘汰，per-key 计数恒为 0，密钥选择层的 RPM 退避完全失效（负载越高越失效），热 key 持续被打穿上游 429；现改为每 key 独立的 60s 时间戳滑动窗口（每 key 上限 120 条、写入/读取时自动裁剪过期项）
   * **修复：仪表盘日志面板被刷屏淹没**——每笔 API 调用都写一条"API调用已记录"日志，中等 QPS 下几秒内就把冷却触发、429、密钥失败等真正需要运维关注的告警全部挤出有界日志缓冲；现已移除该逐笔日志（每请求仍有带 key/model 上下文的起止日志）
   * 优化：日志缓冲容量 100 → 200 条，仪表盘可回看更多历史日志
   * **修复：密钥检测后陈旧冷却状态不清理**——曾被 401/403 永久拉黑的密钥，即使重新检测判定有效，运行时也会因陈旧的永久拉黑条目被永远跳过（面板显示"有效"但从不使用）；现检测完成后自动清空全部冷却状态
   * 文档：密钥选择层补充 fill（粘性）模式每批恒为 1 个 key 的语义说明（有意的反指纹设计，非 bug）
* v1.0.10（第四轮优化：反风控 + UI 修复 + 性能）
   * **修复：密钥冷却机制失效**——冷却标记仅存在于从未被调用的错误处理函数中，429 限流密钥会反复被选中反复撞限速；现已激活，429 冷却 60s、500/503 冷却 5s、401/403 永久拉黑
   * **修复：重试风暴**——聊天重试批次失败后原先零间隔立即发射下一批（最多 15 个 key 连环）；现批间加入 full-jitter 指数退避（0.5s 起、8s 封顶），成功路径零延迟
   * **修复：仪表盘图表恒为零**——前端读取字段与后端返回字段不一致（count vs value），图表无论真实调用量多少都画零平线
   * 修复：`x-goog-api-client` 头与随机 User-Agent 联动（此前 UA 选到 Chrome/curl 却携带 SDK 头，自相矛盾易被识别）
   * 修复：新版 `AQ.` 前缀密钥在上游错误串中未脱敏的问题
   * 优化：UA 指纹池扩充至 13 条并更新到当前主流版本段（Chrome 13x / genai-sdk 1.x，保留旧版本模拟自然分布）
   * 优化：启动密钥探测超时 60s→15s，探测间隔加 0.3-0.8s jitter（消除密钥枚举节奏特征，加速最坏情况启动 4 倍）
   * 优化：前端后台标签页自动暂停仪表盘轮询，回到前台立即刷新；移除日志/图表组件冗余 deep watch
* v0.3.5
   * 修改vertex模式拉取模型链接，为新模型做准备
* v0.3.4
   * 修复持久化问题
* 历史版本更新日志请查看[update](./update.md)
* v0.3.0
   * 翻新vertex模式相关功能，规范拉取模型列表
   * 修复若干bug，提高系统稳定性
* v0.2.8
   * 修复vertex模式下0325exp无法使用的问题
   
* v0.2.7
   * 支持前端配置热更新vertex json
   * 支持前端配置vertex快速模式key
   
* v0.2.6
   * 为ai studio新增gemini原生接口支持，接口格式为/gemini
   * 优化了负载均衡策略
   * 修改了前端样式与配置逻辑，为前端配置选项新增`空响应重试次数`配置
   * 新增windows一键安装脚本
   * 解决 500/503 失败不重试问题
   * 修复若干bug，提高系统稳定性
   
* v0.2.5
   * 警告，本次新增了openai依赖库，非容器部署请拉取安装依赖库
   * 首发适配vertex快速模式，在配置key后，访问支持快速模式的模型时，将首先使用快速模式的key访问
   * 快速模式仅支持gemini-2.0-flash-001,gemini-2.0-flash-lite-001,gemini-2.5-pro-preview-03-25,gemini-2.5-flash-preview-04-17
   * 更新vertex模式ui，前端界面现在可以开启关闭假流式，快速模式与替换快速模式key
   * 新增环境变量`VERTEX_EXPRESS_API_KEY`，为快速模式key
   * 修复若干bug，提高系统稳定性

* v0.2.4
   * 为vertex模式适配gemini-2.5-pro-preview-05-06
   * 修复负载均衡模式bug
   * 优化统计相关计算，占用性能更少
   * 修复若干bug，提高系统稳定性

* v0.2.3
   * 优化了负载均衡策略
   * 重构了持久化模块
   * 新增了模型白名单和请求头白名单模式，对应环境变量`WHITELIST_MODELS`和`WHITELIST_USER_AGENT`
   * 修复了夜间模式下文字颜色显示不正确的问题
   * 前端新增了对 API Key 可用性的检查功能
   * 修复了若干已知问题
* v0.2.2
    * 实现函数调用支持，包括流式和非流式函数调用
    * 修复了dockerfile不使用uv的问题
    * 修复了SKIP_CHECK_API_KEY环境变量相关问题
    * 采用最后8条消息计算缓存键，提升缓存效率
    * 新增key后，如果之前的模型列表为空，会自动拉取模型列表，因此现在不需要在环境变量中预先添加key，可以直接在前端界面添加使用
* v0.2.1beta
    * 为vps/本地部署用户提供持久化支持（测试版），现在所有的配置选项与请求记录都可以持久化存储
    * 为前端添加API实时调用统计图表
    * 为前端新增添加API秘钥功能（注意，如果您没有配置持久化，在这里添加的key在项目重启后会丢失）
    * 添加对函数调用的支持
    * 新增环境变量`STORAGE_DIR`，为持久化存储目录，默认为`/hajimi/settings/`
    * 新增环境变量`ENABLE_STORAGE`，为是否启用持久化，默认为`false` 
    * 修复若干bug，提高系统稳定性
* v0.2.0
    * ui全面焕新，更动态更好看，为api key显示添加分页，适配拥有大量key的用户
    * 隔离vertex模式与ai studio模式日志，ai studio玩家再也不会看到vertex的报错了
    * 拆分web ui密码与连接密码，现在可以安全的把反代分享给其他人了
    * 新增环境变量`WEB_PASSWORD`，为web ui修改设置密码，默认值为环境变量`PASSWORD`的值
    * 修复若干bug，增加系统稳定性
* v0.1.7
    * 添加token计数器，现在可以在前端看到每一个api使用的token数与单模型使用的token数量了
    * 为2.5flash模型适配`thinkingBudget`参数，用户只需在附加参数中添加`- thinking_budget : 1024`即可调整
    * 修复在报错中错误漏出key的问题
    * 为并发缓存功能实现缓存键值计算切换，用户可选择使用最后八条消息或全部消息计算缓存
    * 新增环境变量`PRECISE_CACHE`，为切换缓存计算方法，默认为`false`
    * 修复若干bug
* v0.1.6
    * 为并发模式提供缓存，并发中除了返回的成功请求，其他成功请求将被缓存，若下次请求与本次请求一致，将首先使用缓存内容
    * 为请求添加硬限制，超过每日限定次数的key将不再发送请求，若所有key都达到次数限制，将随机选择一个key请求
    * 添加空响应计数，单次请求空响应重试超过一定次数将直接跳出
    * 修复联网模式bug（感谢**yoolieer**），现在能够正常的启用停用联网模式了
    * 新增环境变量`MAX_EMPTY_RESPONSES`，为空响应重试次数，默认为5
    * 修复若干bug
* v0.1.5
    * 实现vertex热切换，现在在前端面板就可以切换vertex模式与ai studio模式了
    * 为vertex模式实现假流式，环境变量与ai studio模式的假流式相同，均为`FAKE_STREAMING`
    * 优化前端界面
    * 修复若干bug
* v0.1.4beta
    * 为大部分配置项适配热更新，可实时调整配置
    * 前端界面新增适配热更新相关ui界面，可直接调整配置（在前端界面修改的数据在重启后会失效）
    * 适配 vertex ai（基于gzzhongqi/vertex2openai项目开发），在启用vertex模式并配置vertex凭证后，项目将切换为vertex请求模式
    * 新增环境变量`ENABLE_VERTEX`用于启用vertex模式，初始默认为false
    * 新增环境变量`GOOGLE_CREDENTIALS_JSON`用于配置vertex凭证，默认为空
* v0.1.3
    * 应对谷歌加强封锁紧急更新，优化连接逻辑，减少错误发生
    * 修复了在非流式模式下日志暴露key的问题
    * 修复前端界面联网模式无法正确显示
    * 修复前端界面伪装模式字符数量无法正确显示
* v0.1.2beta
    * 为非流式和假流式传输模式新增动态并发功能，用户可自定义初始并发请求数。在全部请求失败时，系统将增加并发请求数，直至达到最大并发请求数。当收到请求时，程序会首先尝试并发处理，若并发处理失败，则根据设定逐步增加并发数。
    * 重构请求处理逻辑，现在能够正确处理各个模式的请求。
    * 新增手动重置统计数据按钮，用户可在点击按钮后输入password重置统计数据
    * 前端环境配置栏目将展示更多功能配置，同时展示卡可折叠
    * 修改重置统计数据时间为北京时间15点
    * 修复若干bug
    * 新增环境变量`CONCURRENT_REQUESTS`用于设置默认的并发请求数，初始默认值为1。
    * 新增环境变量`INCREASE_CONCURRENT_ON_FAILURE`用于设置当请求失败时增加的并发请求数，初始默认值为1。
    * 新增环境变量`MAX_CONCURRENT_REQUESTS`用于设置允许的最大并发请求数，初始默认值为3。
*   v0.1.1
    * 新增联网模式,为所有gemini2.x模型提供联网能力，在模型列表中选择-search后缀的模型启用
    * 新增环境变量`SEARCH_MODE`是否启用联网模式，默认为true
    * 新增环境变量`SEARCH_PROMPT`为联网模式提示词，默认为`（使用搜索工具联网搜索，需要在content中结合搜索内容）`
*   v0.1.0
    * 使用vue重写前端界面，适配移动端
    * 前端界面添加黑夜模式
    * 支持为多模态模型上传图片
    * 可用秘钥数量将异步更新，防止阻塞进程
    * 这次真能北京时间16点自动重置统计数据了
    * 为api秘钥使用统计新增模型使用统计，可分别统计使用不同模型的次数
    * 修改默认api可用次数为100次
    * 降低默认伪装信息长度为5，以减少对上下文的污染
*   v0.0.5beta
    * 新增"**伪装信息**功能，默认开启，可在转发消息中添加随机字符串伪装消息，防止被检测
    * 修复若干bug
    * 为前端界面新增**功能配置**栏目，可检查功能是否开启
    * 北京时间16点自动重置统计数据
    * 在环境变量中新增`RANDOM_STRING`，是否启用伪装信息，默认值为true
    * 在环境变量中新增`RANDOM_STRING_LENGTH`，伪装信息长度，默认为20
    * 为git用户提供单独的`Dockerfile_git`
*   v0.0.4
    * 修改版本更新逻辑，现在为每四小时检查一次版本更新
    * 前端界面所有数据数据实现动态更新
    * 新增**单api使用次数统计**，在原API调用统计下方新增可折叠的单api使用次数统计，同时提供进度条查看剩余使用次数
    * 在环境变量中新增`API_KEY_DAILY_LIMIT`，为单api 24小时最大使用次数，默认值为25
    * 在环境变量中新增`BLOCKED_MODELS`，为需要屏蔽的模型名称，多个模型用英文逗号分隔
*   v0.0.3beta
    * 完善了客户端断开连接的处理逻辑（感谢[@warming-afternoon](https://github.com/warming-afternoon)）
    * 新增"假流式传输模式"，该模式默认开启，以解决在某些情况下客户端断开连接的问题。如需关闭，请将环境变量 `FAKE_STREAMING` 设置为 `false`。
*   v0.0.2 修复了在log中错误暴露apikey的问题，修改了客户端断开连接的处理逻辑（感谢[@warming-afternoon](https://github.com/warming-afternoon)）
