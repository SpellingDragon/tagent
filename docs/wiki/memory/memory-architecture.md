# tagent/memory 记忆存储：链、原文仓与账本

> **活契约页**：逐条对齐当前码面（`memory/`），代码内 `// 契约:` 注释指向本页锚点。分层口径统一于[存储概念地图](../../demos/storage-concept-map.html)：**链**管身份与因果（轻、恒重放）·**原文仓**管字节（重、按需取、可过期）·**账本**管责任（受理/消费/交付）·**其余一切现算**。回放与时光机演示见 [storage-time-travel.html](../../demos/storage-time-travel.html)，术语见 [GLOSSARY](../../GLOSSARY.md)，历史快照见 [PRE-REWRITE-MANIFEST](../../archive/wiki/PRE-REWRITE-MANIFEST.md)。

<a id="overview"></a>
## 一、模块定位与分层

`tagent/memory` 是 tagent 的**事件存储层**：把一条已提交的事实按分区与时间窗落成 KV 键（链），把事实的**消息正文**随事件体存进链里、只把引用账目落进**原文仓**，并在查询时从链推导父边。边界只有一条：**本层不认识 agent 语义**——身份到分区的映射由调用方经 `PartitionIDFromName` 完成，本层只按分区号归档。

| 形态 | 落点 | 生命周期 | 立得住的反事实 |
|---|---|---|---|
| **链**（事实本体） | `<pid>:evt:<窗>:<seq>`、`<pid>:idx:<EventID>`、`<pid>:meta:<窗>`（[§五](#file-segment-store)） | 不可变、恒重放；事件体携带原生负载（含消息正文） | 没有它：状态无单一来源，回退到任意时刻无从谈起 |
| **原文仓** = ref（旧根另带 blob） | `ref:<EventID>`；旧根另有 `blob:<EventID>`（[§三](#event-shape)） | 正文只在事件体内存一份，原文仓只留引用账目与 digest | 取消跨消息共享，避免共享元数据与回滚的架构代价 |
| **父边** | 查询时从持久链推导（[§四](#causal-chain)） | 按需读取、不另存 | 另存父图：链之外多一个需要恢复与对账的副本 |
| **框架 checkpoint** | `checkpoint:<partitionSeq>`（framework 切点）与 `checkpoint:session:<内容指纹>`（会话切点）两类事实（[平台篇 §六](../platform/platform-subsystems.md#framework-checkpoint)） | 先读水位、排水到安静点（无在飞提交/状态应用）后无锁纯读各切片的一致性切面，一身份一不可变事实；会话切点以内容身份为键、不复用分区槽位，恢复以完整 `(agent, session)` 为单位——framework 切点写全局偏移，会话切点只恢复本会话切片且不设全局上界，无本会话切点按该会话完整 WAL 重建；偏移后事实以 `seedFact` 隔离重建，不读覆盖区正文 | 没有它：每个状态持有者自养全史读者，boot 成本随历史增长 |
| **账本**（任务/回执/交付） | `tagent/task/v1/…`（`runtime/state/durable.go`、`assembly/host_delivery.go`） | 逐条追加、不覆盖 | 没有它：只留终态，任务历史没有时光机 |
| **其余现算**（投影/装配/检索页） | 不持久 | 每次重算 | 没有它：presentation 落盘成第二真源 |

文件清单（不列行数，行数必然腐化）：

| 文件 | 职责 |
|---|---|
| `memory/event_body.go` | 事实本体形态 `EventBody`：编码/解码、`Record`、`Ref`、`Event`、`SameFact` |
| `memory/partition.go` | 分区派生 `PartitionIDFromName` 与授权命名空间展开 `PartitionsOf` |
| `memory/query_events.go` | 声明式查询面 `QueryOptions` / `QueryEvents` |
| `assembly/read.go` | 持久链直读：查询、原文引用与父边按需派生，不保留观察表 |
| `memory/recall.go` | 查询时候选嵌入的 `Embedder` 契约，不保留运行期向量表 |
| `memory/replay/` | 投影、段龄轴、折叠、因果链、装配上限（全部现算） |
| `memory/search/` | 检索端口 `Searcher`、融合 `Fusion`、真实 store 上的检索实现 |
| `memory/embedder/` | 嵌入器装配期校验与向量生成 |
| `memory/ledger/` | 原文仓（ref；旧根 blob）、段存储、kv 追加日志与 `AtomicStore` 缝、账本事实面、租约与生命周期 |
| `memory/query/` | 只读诊断投影（装配面诊断读，非存储面） |

<a id="hard-contracts"></a>
## 二、硬契约

| # | 契约 | 含义 | 保障机制（可查证处） |
|---|---|---|---|
| 1 | **事件不可变** | 一个 key 只命名一个事实；写入后的字节永不原地改写 | 同 key 异字节具名拒绝：`ErrFactKeyConflict`（`event_body.go`）、`ErrContentConflict`（`kv_original_store.go` / `segment_store.go` `StoreEvent`） |
| 2 | **槽位与身份一一对应** | `<pid>:evt:<窗>:<seq>` 里装的就是 `EventID` 指向它的那条事件 | `StoreEvent` 一次 `Batch` 同写 evt/idx/meta 三键；`recordOfTierEvent` 拒绝 `body.Key != stored.Key`（`ErrBodyKeyMismatch`） |
| 3 | **正文只有一份** | 消息正文只在事件体的原生负载里；原文仓只留引用账目（scope/format/retention/digest/length） | 写入点 `assembly/facts.go` 一次批同写引用与事件族；读面在引用旁无正文时经事件体读回并按引用的 digest 复算（`kv_original_store.go`） |
| 4 | **声明式查询语义** | 结果 ≡ 全集过滤 → 全序排序 → offset/limit；剪枝与早停只是优化 | 全序键 `(Timestamp, Key)`（`query_events.go` `queryEventRecords`） |
| 5 | **授权 default-nothing** | 空分区集合＝什么都不授权，绝不回落全库 | `QueryOptions.resolvePartitions` 两字段皆空返回空列表；`search.Searcher` 四条红线含同一条 |
| 6 | **越权读作不存在** | scope 外的引用一律读作 miss，连"该 key 存在"都不泄漏 | `ScopedOriginalStore` 三条红线 + `kvOriginalStore.GetScoped` 只在 scope 内匹配（`reference.go`） |
| 7 | **旧格式具名拒绝，不迁移** | 上一版 body 字节按名字拒绝，冷启动重建而非就地猜格式 | `DecodeEventBody` 判据是**顶层是否有 `message` 键**，无则 `ErrEventBody` |
| 8 | **跨批无事务，靠顺序不变量补偿** | `Batch` 是原子单位，批次之间没有事务；正确性由"先写什么后写什么"保证 | 事实两族同批（`ledger.CommitFact`）、段三键同批、交付先登记后发送 |
| 9 | **能力诚实** | 非持久档必须自报不持久，不得假装恢复面存在 | `StoreCapabilities.Durable=false`（`memory` 档）+ 装配告警 `storage tier keeps no record across process exit` |
| 10 | **枚举要么全量要么具名失败** | 部分列表不得被当作完整视图来对账 | `TierFacts.Scan`（`tier_facts.go`）：前缀读失败答 `nil`＋`err`，不答半张表 |

**事实链红线**：任何后台动作（过期、容量、折叠、装配）只能**遮蔽或删除可见性**，不得改写正文与身份。〔活动 WAL 唯一「失去字节」的动作是**把记录移进该会话的历史日志**：移出的每个字节仍在同目录的 `history.log` 里按身份定位读取（[§六](#local-file-kv)），所以已提交事实不改写、不销毁；旧共享根（`<root>/kv/` 一份日志装下所有会话的布局）在本构建下具名拒绝开启，须由运维自行清空，不迁移也不双写。〕压缩只改发给模型的消息视图，`memory/replay` 的投影是链的纯回放：`ApplyProducts`／`RestoreProducts` 只把产物覆盖的条目换掉并就地放置产物，装配按投影上限决定一个条目怎么呈现，两者都不写链。

<a id="event-shape"></a>
## 三、事实形态：`EventBody`、ref 与旧根 blob

一条事实只有**一份**记录形态 `EventBody`；它自描述——解码回查询记录、回捞引用与原事件本体，重启后不需要第二份注册表。

| 字段 | 含义 | 契约要点 |
|---|---|---|
| `Key` | 事件规范身份（hex 拼写） | 与存储键一致，不一致即 `ErrBodyKeyMismatch` |
| `Type` | 冻结事件类型 | 取值见[事件篇](../event/event-architecture.md#const-list) |
| `Timestamp` | 事件时间（Unix 毫秒） | 语义时间轴；排序/窗口/过滤只认它 |
| `Owner` | 该引用登记的地址 | 与 `Format`、`RetentionPolicy` 一起构成 ref 的 scope |
| `Format` / `RetentionPolicy` | 原文格式 / 保留策略 | 现网提交值 `text/plain` / `keep`（`assembly/facts.go`） |
| `Meta` | 元数据投影（原样保留整张表） | `event_summary` 就在这里，**不另存摘要字段** |
| `Message` | 原生模型负载（角色/正文/工具调用/推理） | 正文的唯一权威副本；摘要不从它派生 |
| `Source` / `Target` | 来源与投递地址 | 参与 `SameFact` 的通配比较 |
| `InvocationID`…`ApprovalID` | 血缘标识 | `CallID` 的重复判定范围＝`(InstanceID, InvocationID, DecisionID, CallID)` |

三条派生规则（都是"不存第二份"的直接后果）：

- `Record(partitionID, windowTS)`：摘要从 `Meta[MetaKeyEventSummary]`、正文从 `Message.Content` **读时派生**，所以记录永远等于事件自己说的话。
- `Ref()`：返回 `{Key, Owner, Format, RetentionPolicy}`，**不含 Integrity**——完整性由原文仓对落盘字节计算，派生引用不自带完整性声明。
- `Event()`：逐字段还原；字节没带的字段留空，绝不回填。
- `SameFact(other)`：清掉提交协议自己盖的戳（时间戳、`invocation_id`、`instance_id`、`format`、`retention_policy`）后比对事实本体，`Source`/`Target`/`TaskID` 按"一方未声明即通配"两两比较。**同一次事实的重复提交是幂等成功，同一个 key 换一份内容才是冲突。**

### 3.1 原文仓：一条 ref 账目，正文不另存

| 部件 | 键 | 内容 | 判据 |
|---|---|---|---|
| **ref**（引用账目） | `ref:<EventID>` | `{owner, format, retention_policy} → {digest, length, stored_at}` | 一条 ref 一份授权；正文从该身份的事件体读回，digest 只校验完整性 |
| **blob**（旧根的正文副本） | `blob:<EventID>` | 本条消息的原始字节 | 只由旧构建与无事件的裸 `Put` 写入；新写入不再产，历史字节不改不删 |

| 写入/读取规则 | 行为 | 理由 |
|---|---|---|
| 首次提交（事实） | 一批只写 ref；正文随该事实的事件体同批落地 | 正文一处；账目与事件同批可见，不会只剩半条 |
| 裸 `Put`（无事件可承载） | ref 与 blob 同一批写 | 字节就是唯一副本，不写即丢 |
| 同 key 同 scope 再来一次 | 幂等成功（`return nil`） | 重放与重试不制造第二个事实 |
| 同 key 不同字节 | `ErrContentConflict`：判据读 ref 的 digest，与该根是否存 blob 无关 | 一个身份只站一个事实 |
| 同 key **第二个 scope** | ref 记录里 join 一条账目，引用同一条消息自己的正文 | 同一事实的多个授权不复制；跨 EventID 不共享正文 |
| 读取（`GetScoped`/`ReadSegmentScoped`） | 先按 scope 与 expiry 判定引用，再解析正文：引用旁有正文则读它（旧根逐字节不变），没有则读事件体的 `message.content` 并复算 digest；越权读 = `RecallMissing`，过期读 = `RecallExpired` | 零泄漏：隐藏或过期引用不因正文缺失、损坏或摘要不符而被翻成 `RecallFailed` |
| 缺失/过期/失败 | `RecallMissing` / `RecallExpired` / `RecallFailed` / `RecallFound` 四态分开 | 把 I/O 故障伪装成"空召回"会静默产生错答案 |

**原文过期只有一个执行面**：原文仓按 `StorageConfig.RetentionWindows` 判过期，窗口外的读取具名 `RecallExpired`／`ErrOriginalExpired`（`kv_original_store.go` → `tool/recall/get.go`）；`retention_policy` 的提交值只有 `keep`，原文随链存续。〔原并列的保留租约与生命周期（`retention.go`、`lifecycle.go`、`guard_memory.go`、`lifecycle_config.go`）已整体删除：三个构造的生产调用方恒 0，而两条保护语义各有活载体——原文过期由原文仓承接、未结投递义务由交付账户的未结义务与其会话切片承接（`assembly/host_delivery.go`）——再接一层即第二真相，故不留「在册未接线」第三态。〕

### 3.2 写入路径：谁把正文放进原文仓

唯一的生产写入点是 `assembly/facts.go` 的 `persistFact`，它把一条事实交给 `ledger.CommitFact`（`memory/ledger/segment_store.go`）**一次批提交**：

| 步 | 动作 | 判据 |
|---|---|---|
| 1 | `Segments.GetEventInPartition(partition, key)` 预检（**按本事实所属分区**） | 该分区内已提交且 `SameFact` → 幂等成功；该分区内已提交但内容不同 → `ErrFactKeyConflict`。**同一 key 落在另一分区时预检不命中**，由第 3 步 `CommitFact` 的权威判重具名拒绝（`ErrContentConflict`）——一个身份只站一个事实，跨分区同键不得被分区内的幂等判断静默放过 |
| 2 | 定序：`partition = PartitionIDFromName(Owner.AgentID)`、`window = Timestamp.UnixMilli()`（负值具名拒）、`seq = landedSeq[partition]+1`（`r.landing` 锁内） | 序号在提交前定；`FactCommitted` 与 `FactUncertain` 都前进到该槽，已存在、冲突与明确拒绝不前进 |
| 3 | `ledger.CommitFact(ctx, tier, FactCommit{Record, Ref, Body})`（`assembly/facts.go`），按 outcome 分派：`FactCommitted` 前进 `landedSeq`；`FactAlreadyPresent` 幂等返回；`FactConflict` 回读已存事实具名冲突；`FactUncertain` 不发布事实或投影状态，但保守前进 `landedSeq` 占住可能已落盘的槽，实际落盘结果由未参与该次提交的读取判定 | **原文族与事件族同批落地**：读者见到整条事实或什么都见不到，两族不会一族已提交而另一族缺失；判重与提交在同一临界区内，根的排他写权把其他写者挡在区外；不确定结果只由未参与该次提交的一次开档来判落了什么 |
| 4 | 无提交后向量步骤 | 查询按需读链，在候选上现算嵌入；没有 land 步骤，也没有需要回滚的派生索引 |

三条由此可查证的结论：①无存储档（`tier == nil`）或事实没有 `Owner.AgentID` 时，事实只留在内存，不假称持久；②**原文与段同批，故不存在「正文已落而段未落」的中间态**——一次批要么整条落地要么一个键都不落（`CommitFact` 契约原文，`segment_store.go`）；③**折叠产物同样是这条路径的事实**：`compress.product`（`api/event/compress_product.go`）把五个字段写进事件元数据——`compress_key` 内容寻址的合成负键（`-seg-<hex>`/`-hist-<hex>`）、`compress_request` 回指它答的那条判定、`compress_covered` 换行分隔列出被它吃掉的条目键、`compress_text` 产物正文、`compress_survivors` 幸存者快照（checkpoint 载荷），`Message` 恒空，因为产物是被投影重建的材料而非会话里的一句话。恢复面因此只有一条判据：`RestoreProducts` 读 `compress_text` 重建合成条目，**不重新生成摘要**——摘要的确定性来自「事实即答案」而非重算（重问一次模型就换一套措辞，锚定重建与全量走查的 parity 也就没了），模型访问也只留在 assembly 一侧，本层回放保持纯读。段的band 晋升定档、按档分职与老档模型摘要的三条降级，见[会话篇 §五](../agent/event-flow.md#unified-compression)。

<a id="causal-chain"></a>
## 四、因果：查询时从链推导父边

父边不写在事实里，也不另存一份关系日志。`assembly/read.go` 的 `tierQuerySource.GetParent` 在 newest-first 索引上找到当前键后，取同一 `(PartitionID, SessionID)` 链的下一个非合成键；没有 body 的索引项先提供顺序，缺 session 时才回退正文判定。

| 规则 | 行为 | 判据 |
|---|---|---|
| 提交序 | 父边只按 `(PartitionID, Seq)` 推导，不按事件时间戳重排 | 后提交的早时间戳事实仍是后一条 |
| 隔离 | 只连接同一 `(PartitionID, SessionID)` 的事实 | 两 agent 共用 session id 也不会跨链 |
| 无副本 | 不保留常驻父图或观察表，每次调用直接读链 | 链删除或新增后不需要第二次对账 |
| 内部节点 | 查询面拒收压缩机制事实，trace 遇到不可读祖先时按既有语义停止 | 内部文案不进入模型上下文；checkpoint 事实无会话归属，投影与因果读面按链身份自然跳过 |

隔离（`ChainKey`）仍是承重的：同一 agent 名的两个用户共用分区但**永远不共用 session**，因果回溯不会被跨用户缝合。投影、段龄轴、折叠都按这条链身份重建，重启后与运行期增量逐字节一致。

<a id="partitionidfromname"></a>
### 4.1 分区派生

- `PartitionBits = 10`：名称经 FNV-1a 折进 **0–1023**，`sync.Map` 缓存，同名恒得同号（`memory/partition.go`）。
- **允许碰撞**——分区是为隔离与寻址，不是为唯一性；碰撞只影响共享分区名，不影响事实身份（身份是 `Key`）。
- `PartitionsOf(id, extra)` 把"自己那一份"排在首，再叠加显式授权，去重且保持声明顺序：**授权只能叠加，不能替代自身命名空间**。

<a id="file-segment-store"></a>
## 五、段存储与键空间

链的物理单位是"窗段"：一个分区一个时间窗一段，窗内按 `seq` 追加。三类键**没有数据库级引用约束**，靠键名格式互相指向：

| 键形 | 值 | 维护者 | 消费方 |
|---|---|---|---|
| `<pid>:evt:<WindowTS>:<Seq>` | `EventBody` 字节 | `StoreEvent` | `GetEvent`、`Events`、`Load` |
| `<pid>:idx:<EventID>` | `window:seq` | `StoreEvent` | 按键取槽位（`GetEvent`） |
| `<pid>:meta:<WindowTS>` | `{PartitionID, WindowTS, EventCount, MinTime, MaxTime}` | `StoreEvent`（`nextWindowMeta` 只加宽、只自增） | 段发现、时间包络、`EventCount` |

`StoreEvent`（`memory/ledger/segment_store.go`）的一次提交就是这三键的**同一个 `Batch`**，经 `AtomicStore.Commit` 落成日志里的一帧：①窗口 `WindowTS` 为负 → 具名拒绝，`seq` 由调用方按分区单调分配；②已提交过同一记录 → `return nil`（重复提交是幂等成功），同一槽位换一份字节 → `ErrContentConflict`；③`Commit` 返回成功**之后**才写进分区集合、读缓存与 `count`，失败包成 `ErrSegmentBarrier`，本批任何一个键都不发布，内存态不出现"读得到但没落盘"的事件。

`Events()` 的顺序是 `(PartitionID, WindowTS, Seq, Key)`；`Load()` 只在 body、idx、meta **三件齐备**时发布该记录，缺任何一件就当作没提交过。`SegmentRequest` 按字节切读（`DefaultSegmentMaxBytes = 64 KiB`），越界与 EOF 分开报。发布面的次序是**提交次序**：引擎自己答出已提交键的落盘次序（`CommitOrder`，`journalKV` 逆着盘上的 `order.log` 走），`EachIndexNewestFirst` 逆着它逐条读取（不拷贝、不排序），`EachIndexNewestFirstUntil` 带停点，framework 切面的查找停在第一条无会话的 checkpoint——checkpoint 只由折叠判定、折叠产物与进程关闭请求，不按提交计数或墙钟定期落，所以读最新切面只花它到链尾的那几条，与历史长度无关。引擎不声明次序时（key 序 KV，或未转发 `CommitOrder` 的包装）退化为 `(分区, seq, 身份)` 的槽位次序，代价是装配时一次排序，且答不出跨分区的新旧。**线上不存在 TTL 扫描与墓碑执行**：那套机制已整体删除（删除范围与理由见[§三](#event-shape) 末段）；把记录移进会话历史日志也不让任何已提交事实失去身份。

<a id="local-file-kv"></a>
## 六、kv 层：追加日志与原子存储缝

`localfile`（现名 `journal`）档的 KV 是**按范围分文件的追加日志**（`journal.go`、`session_journal.go`）：一个存储根持有根自己的日志、每个提交过事实的完整 `(agent, session)` 一份活动 WAL、以及一份框架范围 WAL。范围由提交批自己声明的类型化 scope 决定，代码不看 `EventID`、键前缀或当前入口会话来猜归属：nil 范围、不完整归属与跨会话批都以具名错误拒绝。布局是固定的——`sessions/<agent>/<session>/journal.log` 是该会话唯一的活动 WAL，同目录的 `history.log` 是它移出的记录（首次移出创建、此后只追加），框架范围用 `framework/framework.log`，文件名与任何会话活动 WAL 都不同，所以「枚举本根的活动 WAL」不会读进一份历史或框架事实。旧共享根（`<root>/kv/` 一份日志装下所有会话的布局，或 `journal/segments/` 的封段布局、`shard_*.json`）以具名 `ErrJournalLegacyLayout` 拒绝开启：不迁移、不清空、不双写，也不当空根。**提交不封段、不搬迁、不做热索引收缩**：普通提交只追加一帧并做一次屏障；会话到达 checkpoint 切点时把不再有效的记录移进历史日志，再以六步序原子替换活动 WAL——确认历史→写新 WAL→同步→丢弃派生索引→改名覆盖 `journal.log`→同步目录，任一步失败保留最后良好副本并可同身份重试。没有字节、年龄或代数旋钮，也没有归档根声明。日志本体的语义与判据：

| 语义 | 规则 | 判据 |
|---|---|---|
| 持久单元 | `<root>/journal/journal.log`（根自己的日志）、`sessions/<agent>/<session>/journal.log` 与其同目录 `history.log`、`framework/framework.log`：一帧 = 4 字节 payload 长度 + 4 字节 CRC32C + payload | 帧头 8 字节；单帧上限 32 MiB，长度域损坏也不会让读方无界分配 |
| 提交单位 | 一次提交一帧（`journalRecord`：`version` + `puts`/`deletes`），全有或全无 | 当前写 `journalFormatVersion = 2`（含 `committed_at_ns`）；只认 v2，其他版本（含旧的 v1）以 `ErrJournalFormat` 拒开，不做旧格式宽容 |
| 写入 | `journalLog.append` 一次写出整帧，写成功后才更新键地址；地址只存位置，值留在帧里。提交序记在日志旁的 `order.log`（按落盘次序，同 key 各记一次，新的在后，**每行带校验和**），键→位置记在 `slots` 槽表；两者都是可从日志重建的派生载体，**行/记录校验失败即从日志重述而非拒开**（拒开只针对真相字节 `journal.log`） | 写失败的记录不进索引，视图只答得出文件里真有的记录；逆着 `order.log` 走即「最新提交优先」，读最新某一类记录的成本由它到链尾的距离定 |
| 屏障 | 屏障是日志自身的 `fsync`（`journalLog.sync`），空批只走屏障不写帧；驻留集是带字节预算的 LRU，冷值按索引位置回读该帧 | 屏障失败 `ErrJournalBarrier`；成败不可判定 `ErrCommitUncertain` 交调用方重读；预算 1 MiB + 每项 96 字节，驱逐只掉内存 |
| 撕裂尾 | 持写权的 `open` 把半写帧截断到最后一个完整帧；只读视图不改写日志，止于最后一个完整帧并经 `TornTailBytesOpen() (int64, bool)` 具名报告；完整帧校验不过即 `ErrJournalCorrupt` 拒开 | 静默接受一帧损坏＝静默丢一条事实，所以不把损坏帧之前的记录当整份日志 |
| 历史日志 | 移出记录追加进该会话的 `history.log`，帧带 CRC32；重开遇截断或校验不符的尾帧截到最后完整帧并具名报告（`readHistoryFrames`）；切换追加前先截短尾——写权视图截到整帧并重建已确认身份集，读权视图具名拒绝（`TestSessionWALSwitchPartialHistoryAppendKeepsFacts`）；同一记录重复追加按事实身份幂等 |
| 已退役布局 | 根下有 `kv/`（旧共享日志）、`journal/` 下有子目录（如 `segments/`）或 `shard_*.json` → `ErrJournalLegacyLayout` 具名拒开 | 不迁移、不清理、不覆盖：拒绝的就是原目录本身，旧构建仍能读它；本构建只服务新会话布局，旧根由运维自行清空 |
| 引擎无关 | `AtomicStore`（`Read`/`Keys`/`Namespaces`/`Commit`）是唯一引擎面 | 提交全有全无、恰好一次屏障；失败注入包在这条缝上，不命名任何文件布局 |

读口只有两种形状：单 key 取与前缀列举（按 key 排序），**没有区间原语**，也没有"第二个真源"——真源只有 `journal.log`。〔键→位置由盘上槽表回答、提交序由 `order.log` 回答，均可从日志重建。〕提交次序是引擎自己声明的一条附加能力（`CommitOrder`，由 `journalKV` 实现）：它答的是「最新提交优先的键序」，不答值，所以段存储拿它当索引的排序来源，而不是在内存里给无序 map 排一次序。**历史日志不是第二个真源**：它只承载同一会话里不再有效的旧记录，路径由该会话地址决定，没有全局索引文件、没有搬迁清单，也没有跨会话的段目录；一条事实离开活动 WAL 后仍只按它自己的身份被陈述。**定位读**：活动 WAL 不陈述的键到该会话历史日志按帧查找——从最新帧起、遇到第一条陈述即停，成本是答案前面的帧数而不是全部键表。一帧解码后的快照按历史文件的 stat 签名（大小＋修改时间）缓存：文件被写入、原地重写或改名即换代重读，所以同一代的重复 miss 不重走已解码的帧，负查找的成本也不随历史增长。| 句柄预算 | 会话 range 的四个 OS 句柄（`journal.log` 与三个派生索引）在操作之间释放、按需重取（`release`／`acquire`：`SameFile` 与 size 校验，失败即从文件重述）；框架范围与根自有日志的句柄常驻。常驻进程的 fd 不随服务过的会话数增长（`TestSoakContinuity` 的预算读数） | **派生索引与缓存**：`slots`／`order.log`／`order.line` 都能从日志重建，损坏即重述而不拒开（拒开只针对真相字节）。**定位读三态**：`ErrOriginalMissing`（谁都没陈述）／`ErrArchiveMissing`（该会话陈述了而文件或记录不在）／`ErrArchiveCorrupt`（字节、摘要、归属、索引或条目不符）三者不合并；导航条目缺失或不可解析时按该会话 WAL 的帧重建后回答，MUST NOT 直接答成不存在。 **句柄预算**：会话 range 的四个 OS 句柄在操作间释放、按需重取（`SameFile`/size 校验，失败重述），框架范围与根自有日志常驻，常驻 fd 不随会话数增长（`TestSoakContinuity`）。 **关闭判据**：`Unanswered` 读「切片材料（`restoredInputFacts`）＋驻留事实＋切点后尾部」：尾部从热索引新到旧、命中本链首个 `agent_output` 即停，与窗口按身份去重后交 `PendingInputs`；tier 为空或已关只读窗口，维护失败保持 Unjudged（`TestQuiesceUnsettledSingleSource`） | 只追加、不新增文件：首次移出创建一次，此后任何 checkpoint 都不多一份；替换临时件 `.switch` 只在一次替换内存活，不累积成永久段

<a id="store-instance-sharing"></a>
## 七、打开与实例共享

`OpenTier(ctx, StorageConfig)`（`memory/ledger/config.go`）是唯一的打开入口，返回**同一后端的原文仓与段存储**：

| 档 | 后端 | 得到的两个 store | 能力声明 |
|---|---|---|---|
| `memory` | 进程内 `memKV`（同样是 `AtomicStore`） | `newKVOriginalStore(store, nil)` + `newFileSegmentStore(store)` | `Durable=false`（装配期告警明确说"不跨进程"） |
| `localfile`／`journal` | `openSessionRoot(<Root>)`（根自己的日志在 `<Root>/journal`，会话范围在 `<Root>/sessions/<agent>/<session>`，框架范围在 `<Root>/framework`） | `newKVOriginalStore(store, nil)` + `newFileSegmentStore(store)` | `Durable=true` |
| `file` | rustviking CLI（默认 `rustviking`，配置默认 `<Root>/config.toml`） | `newRustVikingKV` 之上的同一对 store | `Durable=true` |

**共享语义（与旧页相反，按当前码面）**：`OpenTier` **没有单例注册表**，共享的是**后端里的那份事实**而不是 Go 对象；两次开档只重放**上次索引所陈述水位以来的窗口**（不读值），值在真正读到时才从帧里取回。**一根一写者由引擎自己保证**：`StorageConfig.WriteRights` 持有 root 的 flock，第二次写权开档以 `ErrRootWriteLocked` 拒绝；只读视图不开写锁、不维护派生索引；热路径的两个 store 只是**同一个 `AtomicStore` 上的两个视图**，谁提交谁就带上自己那一次屏障。

<a id="read-paths"></a>
## 八、读路径

三条读面，各自的授权来源不同，**没有任何一条会因为"没配置"而静默返回全库**：

| 读面 | 入口 | 授权来源 | 返回 |
|---|---|---|---|
| 声明式查询 | `QueryEvents(ctx, QueryOptions)`（`memory/query_events.go`） | `PartitionIDs`（default-nothing） | `[]EventReference`（键/类型/摘要/时间） |
| 检索（召回） | `search.Searcher.Search(ctx, Query)`（`memory/search/port.go`） | `Query.Partitions`（空集＝不授权任何分区） | `[]ledger.OriginalRef` + 续页游标 |
| 原文读取 | `GetScoped` / `ReadSegmentScoped`（`memory/ledger/reference.go`） | `ReadScope{owner, format, retention_policy}` | 字节或四态结论 |

**声明式语义**：结果 ≡ 过滤（分区 → 类型 → 时间窗 → 关键词）→ 全序 `(Timestamp, Key)` sort（desc 时两者同时反向）→ offset/limit。关键词匹配是"任一词命中即算命中"的大小写不敏感子串匹配，作用在摘要或正文上；空关键词视为全部匹配。这类"可观察结果只由这几步决定"的性质，是分片布局能被替换的唯一前提。

**持久链直读**（`assembly/read.go` 的 `tierQuerySource`）：检索与按键回捞都直接读链，没有观察表或 land 步骤。查询先 `Validate` 并解析授权分区，再只读取准入分区的正文；空授权不读任何分区，未授权分区的损坏也不会泄漏进结果。`recordOfTierEvent` 拒绝 `body.Key` 与存储键不一致及压缩机制事实。

**装配面**（`assembly/read.go` `supplyRetrieval`）：持久链直读 → 查询时候选嵌入 → `NewStoreSearcher`。没有嵌入器时不调用嵌入，检索只走关键词腿——这是契约写明的**零变化行为**。原文回捞的 scope 既不出自调用点，也不在装配期绑定：装配期只把原文面接到 `RecallPort`（`assembly/host_document.go` 的 `toolsFor` 写 `reads.Originals = recallPort`），每次读的 scope 由命中引用自述的 `Reference.ReadScope()` 给出（`tool/recall/get.go` 原样传入），调用点拿到什么用什么，无法放宽。`ledger.NewScopedReader` 是把 scope 在构造期绑定的同形读法，产品零构造，只在测试面按 scope 精确召回。

<a id="inmemory-retrieval"></a>
## 九、检索与融合

检索端口只给**引用**，不给正文：命中是"哪条事实"，正文永远留在原文仓按 scope 取。这是"索引是派生结构、永不是真源"的落点。

| 规则 | 行为 |
|---|---|
| 查询必须有检索内容 | `Text` 为空 → `ErrQueryTextMissing`（listing 不是降级形态） |
| 页有界 | `DefaultLimit = 20`；`Limit <= 0` **不是**无界，而是回落到默认值 |
| 游标 | 不透明、绑定到产生它的查询（文本＋过滤集），换条件即 `ErrCursorUnbound`；游标**不携带授权** |
| 关键词腿 | 映射成 `QueryOptions`：`Text → Keyword`、`Since/Until → Unix 毫秒`、固定最新优先；分区集合由读缝注入，方法本身**不带**分区 |
| 向量腿 | 只读授权范围内的候选、整批打分再按 `vectorTopK` 切；嵌入失败或空向量 = 空腿，不报错 |
| 融合 | RRF：`score = Σ 1/(K + rank)`，`K = 60`，rank 自 0 起；同分取**更大 Key**，再按 `(Owner.AgentID, Owner.SessionID, Format, RetentionPolicy)` 升序 |
| 退化 | 空向量腿与 `keyword_only` 走**同一段代码**（`keywordOnly`），两者逐字节相同 |
| 未接线策略 | `vector_only` 具名拒绝 `ErrStrategyUnwired`（没有消费者）；未知策略 `ErrStrategyUnknown` |
| 调参 | 腿界由机制常量派生（两条腿都取 `DefaultLimit`，融合 `K` 取 `RRFRankConstant`），没有独立写入口：`SetRetrievalTuning` 及其负值拒绝已删，`TestRetrievalTuningDerived` 断言该写入口不存在 |

融合端口自身的红线：只把两条腿合成**一个有序引用集**、不越权读腿、不用正文副本回答融合命中。分页在融合之前由检索端口完成，融合不发放续页。

<a id="embedder-contract"></a>
## 十、Embedder 契约

`memory/embedder` 把"文本 → 向量"钉成装配期契约，而不是运行期惊喜：

| 阶段 | 规则 | 拒绝 |
|---|---|---|
| 声明校验 | provider 属于已知集合（`openai`/`zhipu`）、model 非空、`Dimensions > 0`、覆盖 endpoint 必须是绝对 http(s) | `ErrEmbeddingDeclaration` |
| key | 密钥在装配期读取；未设或为空即具名拒绝，不构造必败实例 | `ErrEmbeddingKey` |
| 生成 | 尊重 ctx；空文本拒、空向量拒、宽度不符拒 | `ErrEmptyText` / 具名错误 |
| 未接线 | 没有绑定嵌入器时 `Embed` 返回 `ErrEmbeddingUnwired`，调用方按"功能关闭"降级为关键词 | `ErrEmbeddingUnwired` |

候选嵌入只在**查询时**进行：`StoreSearcher.vectorLeg` 先读取授权候选，再逐条调用 `Embedder.Embed`，没有嵌入器时只走关键词腿。启动和提交事件不生成、不缓存向量，因此不存在慢嵌入阻塞事实提交或启动预热的问题。

<a id="rv-cli"></a>
## 十一、rustviking CLI 后端

`file` 档把 KV 交给外部 CLI（`memory/ledger/rustviking_kv.go`）：

- **一条命令一份 JSON 信封** `{success, data, error}`；`success=false` 或非信封响应都包成 `ErrRustViking`（带 CLI 的 stderr 原文），**不猜**。
- 读：单 key `kv get -k <key>`；前缀 `kv scan -p <prefix> -l 1000000`（按 key 序）。
- 值一律 base64 跨进程；**取不存在的键返回 `null` value 而不是报错**——包装层把它翻译成"缺键"，与"CLI 起不来"严格区分（`cliEntry.Value *string`）。
- 写：`kv del` 全部先跑，再 `kv put` 逐个跑；一次调用一个键。因此"提交成功"意味着 CLI 已接受，**没有暂存态跨过调用**；代价是批量提交没有跨键原子性，正确性回到[§二](#hard-contracts) 第 8 条的顺序不变量。
- 结束前回 `ctx.Err()`：取消即失败，不把半批当成功。

<a id="gaps"></a>
## 十二、已知缺口与演进方向

| 缺口 | 现状与防线 | 候选方向 |
|---|---|---|
| **历史日志只增不减，保留量按会话计费** | 会话 WAL 的保留量按该会话的有效事件、消费者状态与增量计量（口径见[§六](#local-file-kv)，`TestSessionWALCostFollowsActiveWork`）；MUST NOT 把两类增长合成一个有界承诺——活动 WAL 只收不再有效的记录，历史日志只追加、没有回收或重写，所以**总字节随历史增长**，只有「固定答案下的读数不随无关历史增长」是可证的。**索引回放只读上次索引所陈述水位以来的窗口**（停稳根该窗口实测 0 字节）；开档校验随该范围日志增长（`TestOpenIntegrityScanIsTheWholeLogAndGrowsWithIt`），`JournalBytesOpen` 只报索引窗口那个量；常驻导航只按本进程问过的键收敛，不建全键表（`TestSessionNavigationResidentIsBounded`）；WAL 替换失败的观察点是具名 `ErrCommitUncertain` 与 `ErrJournalMaintenanceFailed`，没有独立告警行 | 历史日志的保留策略与回收（当前无）；压实（把仍持有的键重写成新日志再原子换入，当前无） |
| **原文仓无回收面：过期只判不删，孤儿无清扫** | 召回窗口经 `StorageConfig.RetentionWindows` 由 `OpenTier` 注册进原文仓，窗口外的读取具名 `RecallExpired`／`ErrOriginalExpired`，`retention_policy` 提交值只有 `keep`，原文随链存续；事实经 `ledger.CommitFact` 一次批同写 ref 与事件族，正文只在事件体里，「正文已落而段未落」的中间态不存在（`segment_store.go`），但**无事件可承载的 `Originals.Put`** 失败即留无人引用的 ref/blob | 无 TTL 与回收执行器（三器零调用且销毁路径违「已提交事实不销毁」，留/删已裁为删），不再引入过期执行器；孤儿清扫的候选是「其余原文写入点收进同批」或「以链为真源的清扫器」（当前无）；接线前不得声称"按策略过期" |
| **`file` 档批次无原子性** | 一次 CLI 调用一个键；中途失败留半批 | 依赖顺序不变量与重试幂等；或在 CLI 侧提供批量原子命令 |
| **检索向量腿按需计算** | 装配面传 `nil` 嵌入器即纯关键词；有嵌入器时查询候选项现算；`vector_only` 无消费者 | 不保留运行期向量表或持久索引 |
| **旧格式与旧布局都只拒不留** | `DecodeEventBody` 按名字拒绝上一版 body（判据见[§二](#hard-contracts) 第 7 条）；日志记录只认 `journalFormatVersion = 2`，其他版本 `ErrJournalFormat` 拒开；根下有 `kv/` 或 `journal/segments/` 等旧布局时 `ErrJournalLegacyLayout` 具名拒开，不读也不改写 | 只服务新会话布局，不做就地迁移；旧共享根由运维自行清空（本构建没有迁移或折回工具） |
