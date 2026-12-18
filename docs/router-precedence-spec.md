# Spine HTTP 路由架构收敛规格书（Specificity Precedence + 容错增强）

- **状态**：已完成并验证通过（Implemented & Verified, 2026-12-17）
- **验证摘要**：`go test -race -count=1 ./transport/http/...` 与 `cmd/protoc-gen-go-http/v3` 全绿；`FuzzServeMuxParity`（60s / 635,339 次）与 `FuzzSlotFallback`（60s / 687,933 次）零失败；真实 236 条 GitHub v3 API 路由表差分对比（扁平与 15 组嵌套 `Router.Group`）零差异，4 组歧义路由对均与原生一致触发冲突并支持 RE2 消歧；236 路由基准（Apple M4 / Go 1.27.3）确认封装层额外开销严格为常数 $O(1)$（命中 +379~389 ns / +1280 B / +12 allocs，404/405 +359~374 ns / +800 B / +8 allocs）。
- **适用模块**：`transport/http`（`cmd/protoc-gen-go-http` 保持现有生成契约兼容）
- **目标版本**：`github.com/apus-run/spine/v3`

---

## 1. 背景与核心决策

在移除 `github.com/gorilla/mux` 并迁移到 Go 1.22+ `net/http.ServeMux` 的过程中，当前 `transport/http` 为了 100% 模拟 Gorilla Mux 的**注册顺序优先（registration-order precedence）**语义，引入了大量自研路由索引代码：

- `ordered_routes.go`（~390 行）：按通配符形态拆分多棵 `http.ServeMux`、自建 `routeNode` 字典树、`first` 注册序号剪枝、`routeEndings` 与 `commonTail` 剪枝；
- `scope_match.go`（~160 行）：为可变深度正则 `PathPrefix` 模拟 Gorilla `PathPrefix(...).Subrouter()` 的父子双重捕获与边界重切分；
- `regex_route.go`（~400 行）：维护与原生路由交叉竞争的 `order` 排序逻辑。

### 核心决策

1. **放弃硬模拟 Gorilla 的“注册顺序优先”**，正式采用 Go 1.22+ `http.ServeMux` 的**最具体优先（Specificity Precedence）**作为唯一路由优先级契约。
   - 静态路径 `/users/me` 恒优先于 `/users/{id}`，不再受代码注册顺序影响，从根源消除“调换两行注册代码导致线上路由被遮蔽”的隐患。
2. **回归单 `http.ServeMux` 主干（KISS 原则）**，砍掉多 `ServeMux` 分组与自建顺序剪枝树，大幅降低长期维护与回归成本。
3. **聚焦两大生产核心**：
   - **路由匹配能力增强**：AIP-136 自定义动词（`:action`）、RE2 正则约束与同路径多约束回退、同构通配符名重映射、`StrictSlash`、精确 `404/405 Allow`。
   - **生产级容错能力加固**：注册期冲突可读诊断、启动冻结防竞态、未命中高基数指标防护、畸形路径与编码边界防御、流式/升级协议零破坏。

---

## 2. 契约边界：非目标与零破坏保证

### 2.1 明确的非目标（主动舍弃的历史包袱）

- **跨形态重叠路由的注册顺序优先**：先注册 `/{tenant}/items` 后注册 `/acme/items` 时，按 Go 1.22+ 规则 `/acme/items` 胜出，不再由先注册的通配符拦截。
- **跨原生与正则路由的注册序号交叉竞争**：采用清晰的分层优先级，不再维护跨引擎 `order` 抢占。
- **可变深度正则 `PathPrefix` 下的 Gorilla 歧义双重捕获**：例如 `PathPrefix("/tenants/{t:.+}")` 与子路由 `/files/{rest...}` 共享歧义边界时，不再模拟 Gorilla 的独立父级贪婪捕获。`PathPrefix` 保持清晰的字面量或单段约束前缀语义。

### 2.2 零破坏保证（保持 100% 兼容）

- **公共 API 签名不变**：`Server`、`Router`、`Context`、`RouteBinding`、`PathBinding`、`LegacyRoute` 及所有 `ServerOption`（`PathPrefix`、`StrictSlash`、`NotFoundHandler`、`MethodNotAllowedHandler`、`WithGRPC`、`Filter` 等）签名完全保留。
- **代码生成器不变**：`cmd/protoc-gen-go-http` 继续生成 `r.HandleBindings(...)` 与零反射 `UseDefaultPathDecoder(ctx)` 直赋代码，无需重新生成或破坏已有 `_http.pb.go`。
- **单端口多协议不变**：HTTP/1.1 + h2c + 原生 gRPC（`WithGRPC`）、SSE、WebSocket、HTTP 1xx（如 103 Early Hints）行为完全保留。

---

## 3. 目标架构设计

请求分发遵循线性、可预测的四层流水线：

```
transportHandler (Timeout / Transport Context)
  -> Server Global Filters
  -> WithGRPC (HTTP/2 + application/grpc 直接移交)
  -> PathPrefix 作用域校验
  -> HandleHeader 优先分发 (Operation = "http.header")
  -> 路由分发核心：
       [Layer 1] 单实例原生 http.ServeMux (+ routeSlot 槽位扩展)
       [Layer 2] RE2 正则路由表 (+ regexAnchor 索引兜底)
       [Layer 3] StrictSlash 尾斜杠 301 重定向探测
       [Layer 4] 精确 404 / 405 Allow + 自定义 Error Handler
```

### 3.1 Layer 1：单实例原生 `http.ServeMux` + `routeSlot` 槽位扩展

所有标准 RESTful 路由、`{rest...}`、`{$}` 及 `protoc-gen-go-http` 编译生成的 `HandleBindings` 路由统一注册到**单个主 `http.ServeMux`**，直接享受标准库的 O(1)/基数树匹配与最具体优先语义。

为补齐 `ServeMux` 原生缺失的匹配能力，引入轻量的**同构槽位表（`slots map[slotKey]*routeSlot`）**：

- **槽位键归一化**：将 `(method, host, normalizedPattern)` 作为槽位键（其中 `normalizedPattern` 将所有单段通配符 `{foo}` 归一化为 `{_}`，末尾 `{bar...}` 归一化为 `{_...}`，保留字面量与 `{$}`）。
- **同构合并能力**：
  - 同一路径模式下的普通路由与多个 AIP-136 自定义动作（如 `POST /books/{id}`、`POST /books/{id}:publish`、`POST /books/{book}:archive`）自动合并到同一 `routeSlot`，只向 `http.ServeMux` 注册一次；
  - `routeSlot.actions` 保持 O(1) map 按 `:action` 后缀分发，并自动剥离最后一段通配符上的 `:action`；
  - 若同一槽位内不同路由使用了不同通配符名（如 `{id}` vs `{book}`），通过 `entry.wildcards` 在命中后自动完成 `PathValue` 重映射；
  - 保留显式 `HEAD` 注册优先于 `GET` 隐式 `HEAD`。
- **零额外反射**：`HandleBindings` 与 `UseDefaultPathDecoder(ctx)` 的快路径保持不变。
- **执行红线（必须走 `mux.ServeHTTP`）**：`mux.Handler(r)` 仅允许用于只读探测（判断命中类型、是否需要走正则/重定向或收集 `Allow`）；**真正执行原生路由必须调用 `mux.ServeHTTP(w, r)`**，严禁直接调用 `mux.Handler(r)` 返回的 `h.ServeHTTP(w, r)`，否则会绕过 Go 1.22+ `ServeMux` 的通配符解析，导致 `r.PathValue(...)` 全部为空。

### 3.2 Layer 2：RE2 正则路由扩展（仅承接原生无法表达的模式）

仅当路径包含以下语法时进入正则引擎（由 `needsPathRegexp` 判定）：
- 冒号正则约束：`{id:[0-9]+}`、`{lang:en|zh}`
- 段内嵌变量：`/files/{name:[a-z]+}.{ext:jpg|png}`
- 跨段正则：`{rest:.+}`

**匹配规则与简化**：
1. **清晰的两级优先级**：
   - 先由主 `http.ServeMux` 执行 `mux.Handler(r)` 探测。
   - 若主 `ServeMux` 命中**精确路由或通过 `:action` 校验的槽位**，直接执行（静态路由自然优先于正则；仅当主 `ServeMux` 未命中，或命中的是未通过 `:action` 校验的槽位，或命中泛通配而存在更具体的单段正则约束时，才由正则引擎兜底——具体策略在 3.2.1 明确）。
   - **3.2.1 原生通配与正则的明确优先级**：
     - 静态字面量（如 `/items/latest`）永远优先于正则（如 `/items/{id:[0-9]+}`）；
     - 正则约束（如 `/items/{id:[0-9]+}`）优先于同位置的无约束通配（如 `/items/{slug}`）；
     - 同路径多个正则约束（如 `/items/{id:[0-9]+}` 与 `/items/{slug:[a-z]+}`）按注册顺序依次校验，不匹配即回退下一候选，**绝不触发 `ServeMux` 冲突 panic**。
2. **RE2 约束与索引**：
   - 保持 `regexp/syntax.Parse` 独立校验每个变量约束，强制禁止捕获组 `(...)`（必须使用非捕获组 `(?:...)`），启动期 fail-fast。
   - 保留 `regexAnchor`（选取候选最少的必现字面量建桶），避免大量共享动态前缀的正则路由退化为 O(N) 线性扫描。
   - 移除 `ordered_routes.go` 中跨引擎 `order` 比较逻辑与 `scopedTails`。

### 3.3 Layer 3：`StrictSlash` 尾斜杠容错

- 开启 `StrictSlash(true)` 时：
  - 若请求未命中精确路由，但切换尾斜杠（去 `/` 或补 `/`）后能在原生 `ServeMux`（且通过 `:action` 校验）或正则引擎中命中，则返回 `301 Moved Permanently`；
  - 严格保留 `RawQuery` 及路径中原有的 `%2F` 编码，不破坏参数值；
  - 若 `/item` 与 `/item/` 均已显式注册，各自直接命中，不触发重定向。
- 关闭 `StrictSlash(false)` 时，尾斜杠不匹配直接进入 404/405 判定。

---

## 4. 生产级容错能力加固清单（Fault Tolerance）

| 编号 | 容错维度 | 风险场景 | 设计与加固措施 |
| :--- | :--- | :--- | :--- |
| **F1** | **注册期冲突诊断** | 两个歧义原生模式（如 `/posts/{id}/edit` 与 `/posts/latest/{action}`）导致 `ServeMux.Handle` 裸 panic，难以定位来源 | 在 `Server` 注册封装层记录已注册的原始模式与模板，捕获并包装 `ServeMux` 冲突 panic，输出包含**方法、新旧模板、冲突模式**的清晰诊断信息（启动期 fail-fast，不静默覆盖） |
| **F2** | **并发安全冻结** | 服务运行后业务代码误调用 `Route`/`Handle` 触发竞态 | 保留 `frozen atomic.Bool`（`Start` 或首次 `ServeHTTP` 置位），后续注册立即 panic |
| **F3** | **精确 `404` vs `405 Allow`** | `:action` 不存在或正则不匹配时，底层通配符误报 `405` 或泄露无关 Method | 仅当路径匹配且 `:action`/正则约束全部通过、仅 Method 不匹配时才返回 `405`，并汇总真正匹配该路径的所有合法 Method（含 `GET` 隐式 `HEAD`）排序后写入 `Allow` 头；其余一律 `404` |
| **F4** | **监控高基数防护** | 恶意扫描器请求大量随机 404 路径，污染 `Operation`/`PathTemplate` 打爆 Prometheus/OTel 指标 | 未命中、`:action` 失败、正则失败、框架重定向均**不执行路由级 Filter/Middleware**，清空 `r.Pattern`，`Transport.Operation()` 与 `PathTemplate()` 固定收敛为 `http.unmatched` |
| **F5** | **畸形路径与安全边界** | `//`、`/./`、`/../`、空路径、非 `/` 开头、`CONNECT`、`%2F`/`%252F` 导致重定向死循环或 `PathPrefix` 租户绕过 | 统一复用 `ServeMux` 规范化清洗逻辑；确保 `%2F` 在原生单段参数中不被拆段；`PathPrefix` 校验先于 `HandleHeader` 和路由分发；RE2 保证线性时间防 ReDoS |
| **F6** | **流式与协议透传** | 包装 `ResponseWriter` 丢失 `Flush`/`Hijack`，破坏 SSE、WebSocket、1xx 响应或自定义 404/405 状态码 | 保留 `statusWriter` + `deferredWriter` 的 `Unwrap()`、`Flush()`/`FlushError()`、`Hijack()` 透传及 1xx 放行机制；自定义 `MethodNotAllowedHandler` 不可篡改状态码与 `Allow` 头 |
| **F7** | **零反射安全降级** | 自定义 `RequestVarsDecoder`、替换默认 `form` codec、或 Filter 提前读取 `ctx.Vars()` 时直赋路径与缓存不一致 | 保留 `UseDefaultPathDecoder(ctx)` 守卫条件，任意条件不满足时无感降级回 `ctx.BindVars(&in)` |
| **F8** | **原生参数注入完整性** | 直接调用 `mux.Handler(r)` 返回的 `http.Handler` 会绕过 Go 1.22+ `ServeMux` 参数解析，导致 `r.PathValue` 为空 | 强制规定 `mux.Handler(r)` 仅用于只读探测，命中原生路由的执行入口统一走 `mux.ServeHTTP(w, r)`，并在单元测试中覆盖所有原生通配符与 `{rest...}` 的 `PathValue` 断言 |
| **F9** | **同形状不可达与无副作用隔离** | 同形状槽位中无守卫兜底路由注册在有约束路由之前导致后续路由死代码，或守卫失败时污染 `PathValue` / 泄漏兄弟路由参数名 | 无守卫兜底之后再注册同形状路由时在注册期报错（含 `unreachable` 与 `file:line`）；守卫/校验失败不得改动 `PathValue`，且命中路由绝不可读取兄弟路由独有参数名 |

---

## 5. 文件级变更清单

| 文件 | 变更动作 | 说明 |
| :--- | :--- | :--- |
| `transport/http/ordered_routes.go` | **大幅瘦身 / 重命名为 `mux_router.go`（或精简保留）** | 删除多 `ServeMux` 分组（`groups map[string]*http.ServeMux`）、`routeNode` 字典树、`routeEndings`、`commonTail`、`methodBit` 剪枝；替换为单 `http.ServeMux` + `slots` 槽位表 + 冲突诊断包装 + 精确 404/405 汇总 |
| `transport/http/scope_match.go` | **删除** | 移除 Gorilla 可变深度正则挂载的双重捕获与 `compileScopedTail` 逻辑 |
| `transport/http/regex_route.go` | **精简** | 保留 RE2 编译、非捕获组校验、`regexIndex` 节点与 `regexAnchor`；移除跨引擎 `order` 竞争与 `slot` 耦合字段 |
| `transport/http/regex_anchor.go` | **保留** | 保留最小桶字面量锚点索引（防大量共享前缀正则路由退化） |
| `transport/http/server.go` | **精简并加固** | 接入新单 `ServeMux` 主干与冲突诊断；保留 `frozen`、`WithGRPC`、`HandleHeader`、`statusWriter`、`deferredWriter` |
| `transport/http/route.go`, `router.go`, `compiled_binding.go`, `context.go`, `legacy_route.go` | **小幅清理** | 保持公共 API 与零反射 `HandleBindings` 逻辑不变，清理仅服务于 `ordered_routes`/`scope_match` 的内部胶水代码 |
| `transport/http/testdata/gorilla-v1.8.0.json` | **删除** | 移除 Gorilla 注册顺序基线快照 |
| `transport/http/ordered_routes_test.go` / `scope_regression_test.go` | **重构为 `specificity_routes_test.go` 与 `fault_tolerance_test.go`** | 用 Go 1.22+ 最具体优先契约测试 + F1~F7 容错回归测试替代 Gorilla 注册顺序模拟测试 |
| `cmd/protoc-gen-go-http/*` | **不变** | 现有编译期展开与 `HandleBindings` 生成规则已完全契合本架构 |

---

## 6. 分阶段实施与验证计划

### Phase 1：单 `ServeMux` 主干与同构槽位层
- 实现单 `http.ServeMux` + `routeSlot` 同构合并（`:action`、通配符重映射、显式 `HEAD`）与 F1 冲突可读诊断。
- 严格遵守 F8 执行红线：探测与执行分离，原生路由统一经 `mux.ServeHTTP(w, r)` 分发以保证 `r.PathValue` 完整注入。
- 保留 `StrictSlash` 与精确 `404/405 Allow` 计算。

### Phase 2：正则引擎收敛与清理
- 精简 `regex_route.go`，删除 `scope_match.go` 与多 `ServeMux` 顺序树代码。
- 落实“静态字面量 > 正则约束 > 无约束通配”的清晰优先级与同路径多正则回退。

### Phase 3：四层独立验证与基准驱动优化

完整保留并通过现有回归集（`production_regression_test.go`、`migration_contract_test.go`、`registration_regression_test.go`、`route_binding_test.go`、`header_dispatch_test.go`、`stream_test.go`、`compat_test.go`），并建立以下四层独立验证体系：

#### 验证一：与原生 `http.ServeMux` 的差分 Fuzz（最高优先级）
- **预言机 vs 被测方**：随机生成不含守卫的路由表（`GET`/`POST`/`*`、静态/空 Host、字面量/`{x}`/`{y}`/`{rest...}`/`{$}`/尾斜杠）；预言机直接注册到原生 `http.ServeMux`，被测方随机拆分为 `Router.Group` 前缀 + 相对路径注册到 `spine.Server`。
- **请求变异**：派生合法路径后叠加多余斜杠、`..`、`%2F`、大小写、`HEAD`、`OPTIONS`、未知 Method、其他 Host。
- **强制断言**：
  1. 冲突表等价性：原生 `ServeMux` 注册 panic 的表，`spine` 必须返回/抛出清晰的冲突错误；原生接受的表，`spine` 必须接受。
  2. 命中序号、全部 `PathValue` 键值、状态码（200/404/405/301 `Location`）、`405 Allow` 与原生 `ServeMux` 完全一致；开启 `StrictSlash` 或自定义 404/405 时仅允许在原生 404/405 路径上出现预期差异。
- **门禁**：Go 原生 `go test -fuzz`，种子语料入库 `testdata/fuzz`；本地 `-fuzztime=10m`、CI `-fuzztime=60s` 零失败，任何失败先沉淀最小回归用例再修复。

#### 验证二：同形状回退参考模型与 Fuzz
- **参考模型**：用几十行独立线性模型验证同形状槽位（2~4 条路由、参数名互换如 `{a}/{b}` vs `{b}/{a}`、`:action`、RE2 约束与兜底路由）。
- **强制断言**：命中序号与参考模型一致；命中路由自身参数取值正确；**绝不泄漏兄弟路由独有参数名**；守卫失败**无副作用（不改动 `PathValue`）**；全失败走自定义 `NotFoundHandler`；只执行命中路由的分组与路由级 Filter；无守卫兜底后继续注册同形状路由必报 `unreachable`。
- **门禁**：同验证一（本地 10m / CI 60s），外加固定手工回归用例（参数互换、同名不同位置、`{rest...}`、空段 `{id}` 不匹配）。

#### 验证三：缺口补测（真实文件服务 + 404/405 边界 + 高并发）
- **真实文件服务（`fstest.MapFS`）**：挂载 `HandlePrefix("/assets/", http.StripPrefix("/assets/", http.FileServerFS(fsys)))`，覆盖 200 内容、不存在走自定义 404、路径穿越（`../`、`%2e%2e`、反斜杠）、无 `index.html` 目录列表策略、`/assets/index.html` 重定向保留前缀、`Range` 请求与分组 Filter 生效。
- **守卫失败 vs 405 边界**：固化单方法约束失败返回 `404`、方法不存在返回 `405 + Allow`、同路径多方法各自独立校验。
- **并发压测**：1000 goroutine 并发请求同形状路由（`-race`）断言响应参数零串扰；注册与启动并发竞争循环 50 次（`-race -count=50`）确保冻结只生效一次且无竞态。

#### 验证四：真实大路由表迁移对照
- 使用公开大路由表（如 GitHub API ~200 条路由）或真实业务路由表录制黄金基线，重放后将差异归类为“预期内 / 缺陷 / 能力缺口”，要求**缺陷类为 0**。

#### 基准修正与性能采纳纪律（Benchmark-First）
- **第 0 步（修正基准）**：所有场景统一使用相同的空 handler（消除 handler 自身格式化分配噪音）；增加 200 条路由大表基准并直接对比原生 `http.ServeMux`，验证额外开销为常数 $O(1)$。
- **候选优化（先测再改，不凭感觉）**：
  1. `routeSlot.ServeHTTP` 多通配符重映射使用栈上定长数组（如 `[4]string`）替代 `make([]string, n)`，超长时再回退切片；
  2. `StrictSlash` 探测使用浅拷贝 `*r`（仅替换 `URL`）替代深拷贝 `req.Clone`，防止 404 洪水时随 Header 数量线性放大分配；
  3. **不盲目池化 `statusWriter`**：规避 handler 返回后异步持有 `ResponseWriter` 导致的数据串扰风险；
  4. **已具备优势保持**：`spine` 已通过 `statusWriter.matched` 避免自定义 404/405 场景下的二次匹配，重构中严禁退化。
- **采纳规则**：统一使用 `go test -bench=. -benchmem -count=10` + `benchstat` 比较中位数与波动；目标基准提升 $\ge 10\%$ 且其余基准无退化、验证一与验证二 Fuzz 全绿方可合入；不确定热点时先跑 `-cpuprofile`。

#### 最终验收命令
```bash
go test -race -count=1 ./transport/http/...
go test -fuzz=FuzzServeMuxParity -fuzztime=60s ./transport/http
go test -fuzz=FuzzSlotFallback -fuzztime=60s ./transport/http
go test -bench=. -benchmem -count=10 ./transport/http/...
(cd cmd/protoc-gen-go-http && go test -race -count=1 ./...)
```
