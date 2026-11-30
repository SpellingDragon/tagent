# code-documentation Specification

## Purpose

代码注释与文档的双层真源契约：代码只保留 go doc 契约注释与指向长期文档的单行索引，机制/理由/过程一律外迁（wiki 承载机制、specs 承载已接受需求）；注释清扫以机器等价证明护住"只动注释"，生成式 API 文档与源同源同步。源于 `restrict-comments-to-godoc-and-index`（2026-09-30 归档），索引目标终裁仅 `docs/**`。
## Requirements
### Requirement: 代码注释形态白名单

Go 源文件中的注释 SHALL 只存在两种形态：package/声明的 go doc 契约注释，与指向长期文档的单行索引。编译器/工具指令与一行式 `TODO(owner):` 作为机械语法豁免，豁免集合 SHALL 显式穷举于扫描器规则表。代码中 MUST NOT 存在设计理由、实现机制叙述、迭代过程记录或历史对比类注释。

#### Scenario: 实现叙述被识别并迁出

- **WHEN** 某声明的注释描述「先做 A 再在 X 锁内完成 B」或「之所以选 A 排除 B」
- **THEN** 该内容判为实现叙述/设计理由，MUST 迁入 `docs/wiki/`（机制）或 `openspec/specs/`（契约）后从代码删除，仅可留一行索引指回

#### Scenario: 章节横幅不属于任何声明

- **WHEN** 一段注释以分隔线或裸标题划分文件内部区域，且与其后声明之间被空行隔开（因此不属任何 doc 槽位，也不被 go doc 渲染）
- **THEN** 该注释 SHALL 删除；若标题指的是某声明的职责，MUST 改为该声明的 doc 注释开头，MUST NOT 以「说明文件结构」为由留在体内

#### Scenario: 契约信息不得因清理而丢失

- **WHEN** 一条注释承载单位、nil/零值语义、失败语义、并发安全性或调用方义务
- **THEN** 它属于 go doc 契约，SHALL 保留（可改写为名起始的规范形态）；MUST NOT 以「减少注释」为由删除

### Requirement: go doc 注释的契约边界

doc 注释 SHALL 以所依附标识符名开头，形态限于**简要职责**：至多两个散文段落（是什么、调用方可见的核心语义），段落之间可穿插 `- ` 要点行与 `契约:/规格:` 索引行；第三个散文段落即 `doc-not-brief` finding——输入输出细节、前置/后置条件、失败与幂等语义、并发安全性、默认值与不保证事项 SHALL 迁入 `docs/wiki` 对应小节，doc 内以要点行或索引行指向。物理换行不计深度（Go 作者硬换行成句），叙述段落数才是深度度量。判定准则：换一种实现方式该句仍成立即为职责句；依赖实现步骤或配置细节的句子属于文档，不属于 doc。

#### Scenario: 每个包与导出符号有文档

- **WHEN** 扫描器遍历两模块全部包与导出符号
- **THEN** 每个包 SHALL 有 package 注释、每个导出符号 SHALL 有 doc 注释；缺失即门禁失败

#### Scenario: 第三个散文段落被判厚

- **WHEN** 某声明的 doc 含三个及以上散文段落（物理换行合并计数，bullet 与索引行除外）
- **THEN** 该声明 SHALL 计一条 `doc-not-brief` finding，消息指明「迁文优先：细节先落 docs/wiki 对应小节，再削薄 doc 至职责段落 + 要点」

#### Scenario: 要点行与索引行不受限

- **WHEN** doc 由至多两段职责散文加任意数量 `- ` 要点行与索引行构成，或单句因硬换行跨越多个物理行
- **THEN** 门禁 SHALL 不计厚度 finding——可扫读的要点列表与换行不是厚注释，第三个叙述段落才是

#### Scenario: 削薄不得丢契约

- **WHEN** 一次削薄动作删除了默认值、失败语义或并发安全性的叙述
- **THEN** 该内容 SHALL 已先迁入 wiki 对应小节（`wiki-code-sync` 各门把关）；只删不迁的批次 SHALL 被评审拒绝

### Requirement: 文档索引语法与目标限制

代码内文档索引 SHALL 使用固定语法 `// 契约: <路径>[#锚点]` 或 `// 规格: <路径>`，一行一个锚点，且 MUST NOT 承载解释。允许目标仅 `docs/**`（终裁：初稿曾并列 `openspec/specs/**`，因门实现 `index-root` 只认 `docs/` 且与 design 冲突而剔除——specs 承载已接受的需求，代码契约由 go doc 自持）；MUST NOT 指向 `openspec/specs/**`、`openspec/changes/**`（含归档）或任何过程工件。

注释正文 MUST NOT 出现**外部文档坐标**——变更名（含已归档变更）与计划内坐标（`design line N`、`N.M①` 之类的阶段/验收标准编号、`Red→green`、`Fail-before` 一类过程叙述）。这类引用与"不得指向变更工件路径"是同一条契约的两种写法：读者在代码里看到 `resident-continuity-r2-r4 3.8` 时，无任何长期文档可解析它，等价于把注释的语义外包给一份会被清理的过程工件。判据由 `external-coord-ref` 强制，变更名集合从 `openspec/changes/` 与其 `archive/` 运行时枚举（不维护硬编码名单）；索引行豁免，因为路径是它的合法载荷。

#### Scenario: 注释引用变更名被判为外部坐标

- **WHEN** 注释正文出现某个（含已归档）变更名或 `design line 169` 这类计划坐标
- **THEN** 该注释 MUST 被要求改写为自足的句子，或把所指内容落进 `docs/wiki/` 后改留一行索引

#### Scenario: 索引行中的路径不算引用

- **WHEN** 路径或锚点出现在 `// 契约:`／`// 规格:` 索引行内
- **THEN** 该位置 MUST NOT 触发外部坐标判定（路径是索引的合法载荷）

#### Scenario: 多行测试注释里的索引行独立成行

- **WHEN** 一条测试 doc 采用"意图行＋并列要点"的多行形态，同时需要指向机制文档
- **THEN** 索引 MUST 独占一行、形如 `// 契约: <路径>[#锚点]`，MUST NOT 写成 `- ` 并列要点的一员：索引语法按整行匹配，带要点前缀即不再被识别，其中的路径会退化为未索引引用；该形态与"要点须以 `- ` 起"并不冲突（索引行按索引规则判定）

#### Scenario: 指向过程工件的引用被拒绝

代码注释 SHALL NOT 以变更过程文档为真源：`docs/wiki/` 下的文档与各 `README.md` 是机制与用法的唯一真源，`openspec/specs/` 只承载已接受的需求。注释指向设计说明时 SHALL 指向前者之一。该禁令按**内容**判定，不因注释排版位置而豁免——游离注释（不在 doc 槽内）同样受内容规则约束，否则修正排版会把引用洗白。

- **WHEN** 注释引用形如 `openspec/changes/<name>/...` 或含变更条目号/轮次/日期
- **THEN** 扫描器判违规；该知识若仍有效 MUST 先落入 wiki/specs，再由代码以索引指向

### Requirement: 索引必须落到具体章节

指向长文档的索引 SHALL 携带章节锚点，且该锚点 SHALL 在目标文档中解析得到（显式 `<a id="…">` 或含该词的标题）。判据：读者按索引跳转后 MUST NOT 需要自行在长文档里搜索。若目标文档超过 200 行而未带锚点，即为违规。反向承诺同样成立：被索引指向的契约描述 MUST 在文档中真实存在，并以与代码一致的用词可被检索到。

#### Scenario: 大文档的裸路径索引被拒绝

- **WHEN** 代码写 `// 契约: docs/wiki/x/x.md` 而该文档有上千行
- **THEN** 扫描器判 `index-anchor-required`；作者 MUST 把索引改为 `#锚点` 形式

#### Scenario: 锚点悬空被拒绝

- **WHEN** 索引带 `#some-anchor` 但目标文档中既无同名 `<a id>` 也无含该词的标题
- **THEN** 扫描器判 `index-anchor-unknown`，该批不得通过；若描述确实缺失，MUST 先在文档写清该契约再加锚点

#### Scenario: 目标小节不存在时先补文档并可拆分路径

- **WHEN** 注释所承载的契约在 `docs/wiki/**` 与 `README` 中没有对应小节
- **THEN** 该批 SHALL 先新建长期文档、或按 `docs/wiki/<域>/<机制>.md` 拆分出承载该机制的一篇，登记 wiki 索引后再改注释
- **AND** SHALL NOT 以省略索引、改指 `openspec/changes/**`、或把内容塞进不相关长文的方式跳过
- **AND** 先删注释后补文档 SHALL 判为缺陷：它使已完成的包重新成为未完成（回炉）

#### Scenario: 按行删除注释不得吞掉语句

- **WHEN** 自动脚本按行删除注释
- **THEN** 仅当该行全部为注释时才可整行删除；带尾注的语句行 SHALL 只剥离注释部分
- **AND** 结果 SHALL 由等价门判定 code identical，以证明删除未改变代码

### Requirement: 测试文件的注释政策

测试文件的 doc 槽位 SHALL 只包含一行意图句、可选的并列要点列表（每行以 `- ` 起始），以及文档索引；MUST NOT 包含机制叙述、踩坑记录或用例论证。**折行是被刻意的形态而非违例**：一条契约含多个并列判据时，写成一行星号式长行（曾出现 823 rune 的单行）比分行更难读，因此规范以"行"为排版单位、以"句"为内容单位——散文式续行（非列表标记的第二行）说明论证该去断言消息或 `docs/wiki/`，仍是违例。单行长度 SHALL 有上限（`test-doc-line-too-long`），超限 MUST 拆为要点列表或迁往文档，MUST NOT 靠加长单行容纳。索引行承载路径，MUST NOT 计入长度上限。期望与判据 SHALL 优先由测试名、表驱动用例名与断言消息承载（它们是代码，不是注释）。测试文件的划分与标识命名不属于本契约，由 `openspec/specs/architecture-guardrails`「测试文件族与职责同位」「测试标识不承载迭代编号」约束（同一事实单处，不双重立法）。

#### Scenario: 并列要点允许折成列表

- **WHEN** 一个测试的 doc 由一行意图句加若干 `- ` 要点行构成
- **THEN** 该形态 MUST 通过形状检查，MUST NOT 因"多于一行"被判违例

#### Scenario: 超长单行不得用于容纳段落

- **WHEN** 意图行或任一要点行超过长度上限
- **THEN** 该行 MUST 被要求拆为要点列表或把细节迁入 `docs/wiki/` 并留索引，MUST NOT 通过把整段塞进一行来通过检查

#### Scenario: 用例论证移入断言消息

- **WHEN** 测试体内注释说明「此处期望 X，因为 Y」
- **THEN** 期望 X 移入断言消息字符串，Y 若为长期判据则迁 wiki/specs，测试体注释删除

### Requirement: 注释剥离等价证明

每次注释清扫 SHALL 通过机器证明只改动注释：以基线提交为参照，逐文件剥离全部注释 token 并规范化打印后，与当前版本 MUST 逐字节相同。任一文件出现非注释差异即整批失败并回退。

#### Scenario: 借道改码被拦截

- **WHEN** 清理批次中某文件同时调整了语句、命名或空行以外的格式
- **THEN** 等价门报不一致并指出文件，该批 MUST 回退，重开为「纯注释」与「行为改动」两次独立变更

### Requirement: 注释政策扫描与豁免台账

项目 SHALL 提供扫描器判定：非 doc 槽位注释、命中设计/迭代叙述特征、路径引用不符索引语法、指向过程工件、package/导出符号缺文档。扫描器 MUST 以内容形态为判据（长度不判定合规），违规数 SHALL 为 0 方可准出；每条豁免 MUST 登记规则与理由。

#### Scenario: 新增豁免需显式登记

- **WHEN** 某注释形态需要扫描器豁免
- **THEN** 豁免规则与理由 MUST 进入规则表与批次台账并可审阅，MUST NOT 通过放宽正则或就地注释「例外」实现

### Requirement: 生成式 API 文档与新鲜度

项目 SHALL 从代码注释生成完整 go doc 文档并入库（每包一份＋索引），生成物 MUST NOT 手工编辑。CI SHALL 重跑生成并比较：存在差异即失败，保证文档与代码注释同源同步。

#### Scenario: 注释变更后文档漂移被检出

- **WHEN** 提交修改了注释但未重跑生成
- **THEN** 新鲜度门检出 `docs/api/` 与生成结果差异并失败，要求补齐生成物

### Requirement: 残留判据只收无歧义词，且英文词必须整词匹配

变更残留检测的英文词表 MUST **只收录不会与现在时描述混淆的词**，并且一律按整词匹配。`used to` MUST NOT 作为残留标记：它无法与"被用于/用于"的目的语在词法上区分（`key used to pass external context`、`identity used to mark …`），把它当残留会迫使作者把正确的散文改成绕口表述。同理，任何英文词都 MUST NOT 以子串形式命中（`refused to`、`still-used tool` 曾因此误报）。

已知代价并被接受：少量真正的英文"过去习惯"句会漏报，需由 `previously`、`no longer`、`formerly`、`已移除`、`不再` 等无歧义词承担，或在人工通读时发现。

#### Scenario: 目的语不被判为残留

- **WHEN** 文档注释写 `ExternalContextKey is the RuntimeState key used to pass external context`
- **THEN** 残留检测不得报告该注释

#### Scenario: 子串命中不算残留

- **WHEN** 文档注释含 `refused to adopt` 或 `still-used tool closers`
- **THEN** 残留检测不得报告该注释

#### Scenario: 无歧义词仍然拦截

- **WHEN** 文档注释含 `previously`、`no longer`、`已移除` 或 `旧实现`
- **THEN** 残留检测必须报告该注释，并在结论中给出命中的词

### Requirement: 棘轮只能在其基线记录的扫描面上使用

扫描集合 SHALL 只在一处定义（`scripts/lint.sh` 的 `POLICY_DIRS`），并 SHALL 被写进基线文件本身。规则计数按规则聚合，因此少扫一份树会让**每一条**规则的总数一起下降，与"某批清理真的降低了违例"在数值上不可区分——门必须在读数之前就拒绝这种扫描，而不是等人去发现差值对不上。

#### Scenario: 用小于基线记录的扫描面读数被拒绝

- **WHEN** 以缺少基线所记录目录的集合运行棘轮（读或写）
- **THEN** 门必须以非零码失败，并在报错里报出两侧集合，指明应经 `bash scripts/lint.sh` 使用
- **AND** 基线文件 MUST NOT 被改写

#### Scenario: 记录了却仍漏扫的嵌套模块被拒绝

- **WHEN** 基线记录的集合本身就漏掉树中一个带 `go.mod` 的目录
- **THEN** 覆盖核对必须失败并点名该模块——扫描器跳过嵌套模块，这些文件因此完全不在门内

#### Scenario: 重叠的扫描目录不被接受

- **WHEN** 同一模块内的父目录与其子目录同时被列为扫描根
- **THEN** 门必须拒绝：文件被计两次会抬高每条规则的总数，制造虚假的"新增违例"

#### Scenario: 只测量不裁决的子集扫描仍可运行

- **WHEN** 批量工具需要比较两份快照，或只看某一个包
- **THEN** `-no-baseline` 报告该范围的计数，既不读也不写棘轮，因而不会把局部读数误当成全局裁决

### Requirement: 等价对账仪器的判据完整性

注释/测试合并的等价判定仪器（`scripts/codetools` merge-check 与 comment-check）SHALL 满足：

- **文本归一止步于字面量**：任何对文本做归一的步骤——空白折叠、空行删除、行尾空白裁剪、限定符/别名致盲——MUST NOT 作用于字符串字面量内部。判据是**内容差异不得被归一吞掉**，不限于"空白"一种归一形式：凡把两侧文本抹平的归一器都必须知道字面量在哪里，否则一处未收口的归一器就足以让被改动的固件读起来未改动（假阴，危险方向）。
- **注释剥离覆盖全部注释槽**：行尾注释 SHALL 被剥离，且判定按**槽位类型穷举**而非按常见形态列举——声明行的行尾注释（类型定义、类型别名、import 项）与字段/值声明同属必须清空的槽，漏一个槽就把一次纯注释修改误报为正文变化（假阳方向）。
- **用法自述**：`--map`/`--explain` 的单值语义与"每包一次调用配自己的 map＋explain"的正确形态 MUST 写进用法行自述。
- **误用硬拒**：重复传 `--map`/`--explain` MUST 以用法错误拒绝，MUST NOT 静默保留最后一个值——被丢弃的改名表会以"批次引入的违规"形态反噬读数。显式传入的表文件不可读（不存在、无权限、误传目录）MUST 同样以用法错误拒绝，MUST NOT 静默按空表处理——空表＝豁免面整体失效或改名目录全灭，是零效力表最粗暴的形态。
- **豁免失效检测**：`--explain` 中在本批毫无豁免效力的条目 MUST 报错拒绝。判据是**实际抑制**：一条豁免只有在它压下了一次本应报出的缺失/额外/非 Test 正文变化时才算生效；命中一个两侧俱在且未变的声明、一个从不触发的改名、或一个永不豁免的 Test，均为死条目。死豁免 MUST NOT 冒充"已审阅的例外"，因为一个不压制任何差异的条目恰好是让错误的映射表读起来像被核对过的掩盖面。
- **豁免边界声明**：explain 豁免只作用于非 Test 声明的边界 MUST 在台账中随 Test 类残留一并声明处置路径（补 map 行／换基线口径／另案定性），MUST NOT 以"登记 explain"冒充 Test 类缺口的修复。

仪器严格化之后 MUST 用同一批对**新旧两版仪器做 A/B 复跑**，证明新判据不追溯性推翻既有已声明的读数；若出现唯一差异，必须逐例定性并记录。

#### Scenario: 原始字符串内容变化不被归一吞掉

- **WHEN** 合并前后的两个测试在某反引号原始字符串内仅有空白差异
- **THEN** 等价判定 MUST 报告该差异，MUST NOT 因空白折叠把它判为相同

#### Scenario: 字面量内的键名变化不被别名致盲抹平

- **WHEN** 某固件字符串从 `agent.name` 改为 `other.name`，而代码里同一标识符的别名也被统一改写过
- **THEN** 等价判定 MUST 报告该差异；别名致盲只适用于代码位置的限定符，MUST NOT 伸进字面量

#### Scenario: 行尾注释删除不误报为正文变化

- **WHEN** 某类型声明仅删除行尾注释（如 `latencies []float64 // milliseconds` → `latencies []float64`）
- **THEN** merge-check MUST 判该声明 comment-only，MUST NOT 报 body-changed

#### Scenario: 判据严格化不得悄悄改写历史读数

- **WHEN** 仪器判据被收紧
- **THEN** 该批 MUST 以新旧两版仪器对同一批对复跑并报出新增项数，MUST NOT 只报"新仪器通过"
- **AND** 新仪器在历史批次上报出的每一项差异，MUST 定性为"当批已声明的真实改动"或"新发现的未声明改动"之一

#### Scenario: 重复传单值旗标被拒

- **WHEN** 一次 merge-check 调用重复传入 `--map` 或 `--explain`
- **THEN** 仪器 MUST 以用法错误失败，MUST NOT 静默取最后一个值而丢弃前一张表

#### Scenario: 不可读的表文件被拒

- **WHEN** 显式传入的 `--map`/`--explain` 路径不存在、不可打开或误传目录
- **THEN** 仪器 MUST 以用法错误失败并指明该路径，MUST NOT 按空表继续并让干净包读作 intact
- **AND** 未传该旗标（空路径）MUST 不受影响——不传表与传了一张读不进的表是两种调用

#### Scenario: 零豁免效力的 explain 条目被拒

- **WHEN** `--explain` 登记的某名称在本批未压下任何一次报告（无对应声明、两侧未变、改名未触发，或该名是永不豁免的 Test）
- **THEN** 仪器 MUST 报错该死条目，MUST NOT 让本批读作"干净"
- **AND** 确实压下了一次 helper 删除等真实豁免的条目 MUST 判为生效而通过，使守卫不能靠删空 `--explain` 规避

### Requirement: 源文件职责索引

每个非测试 Go 源文件 SHALL 在其文件级 doc 槽位（package 子句之前）以一行索引声明所辖职责（`// 契约: <docs/** 路径>` 或 `// 规格: <docs/** 路径>`），索引目标 MUST 满足既有「文档索引语法与目标限制」「索引必须落到具体章节」的全部约束。`scripts/` 下的门禁自用工具与 `_test.go`（由测试侧声明义务管辖）SHALL NOT 适用本要求。一个文件声明多行索引时，MUST 各自指向真实小节；无索引的生产文件即 `missing-file-responsibility` finding。

#### Scenario: 无索引的生产文件被拦截

- **WHEN** 扫描器遍历两模块全部非测试 `.go` 文件（`scripts/` 除外），某文件不含任何 `契约:/规格:` 索引行
- **THEN** 该文件 SHALL 计一条 `missing-file-responsibility` finding，消息指明「先在 docs/wiki 建立或找到所辖小节，再落一行索引」

#### Scenario: 索引指向不存在的小节

- **WHEN** 文件补了索引但目标文件或锚点不存在
- **THEN** 既有 `index-target-missing`/`index-anchor-unknown` 零容忍硬门 SHALL 直接失败——文档先行的倒逼闭环不得被空指针绕过

#### Scenario: 测试文件与门禁脚本不适用

- **WHEN** 文件是 `_test.go` 或位于 `scripts/`
- **THEN** 本要求 SHALL NOT 计 finding（测试侧由 `missing-test-responsibility` 管辖，门禁自用工具无 wiki 家园）

### Requirement: 主 spec 与代码同向

主 spec 是能力的事实来源，其现行条款 SHALL 与代码的实际行为同向：一条 SHALL/MUST 所断言的行为，SHALL 能在生产路径上找到承载它的现行实现与公共行为锚。当代码已改变而条款未随，该条款 SHALL 被显式改写为现行语义，MUST NOT 以「历史记载」为由留在现行 Requirements 中继续反向约束。

反向的判定 SHALL 以生产路径实测为据，MUST NOT 以符号名相近或条款措辞相似推定：同一 spec 内相邻两条条款可以一条仍成立、一条已反向，改写面 SHALL 逐条界定。已退役机制的历史备注属历史记录，其内对**现行行为**的断言若被推翻，SHALL 附勘误更正，退役事实本身不改写。

#### Scenario: 禁 LLM 条款与语义综述接线反向

- **WHEN** 主 spec 断言历史综述正文「MUST NOT 改写为 LLM 生成文本」，而压缩消费者对该产物类型调用会话模型的综述面并以有界结果取代正文，且该面在正式装配入口接线
- **THEN** 该条款 SHALL 改写为「机械读法为底、持模型时为有界语义综述、无模型/失败/答空降级回机械」，并以 `assembly/summary_gist_test.go:105`（TestCompressionSummaryRecordsTheGist）、`:135`（TestCompressionSummaryKeepsTheMechanicalForm）、`:400`（TestCompressionConsumerDegradesAFailedSummary）为公共行为锚
- **AND** 同 spec 对段折叠产物的同形禁令 SHALL 保留——消费者的类型闸（`assembly/compress_consumer.go:276`）只放历史综述，段折叠正文仍是机械读法

#### Scenario: 条款点名已无定义的机制

- **WHEN** 主 spec 的现行条款 SHALL 一个在 Go 树零定义的票据事实、压实器或生命周期管理器
- **THEN** 该条款 SHALL 退役或改写为现行 owner，且退役前 SHALL 确认全仓无 spec anchor 指向该 capability（`scripts/gates/check_concept_budget.py:926-927` 拒 superseded 作锚）

#### Scenario: 历史备注内的现行断言被推翻

- **WHEN** 已 superseded 的主 spec 备注断言「现行折叠零 LLM」，而生产装配已挂上综述面
- **THEN** SHALL 在该备注附勘误句更正现行行为，MUST NOT 改写其退役事实部分，也 MUST NOT 把整份历史备注重写

### Requirement: legacy 条款按语义单元退役

legacy 条款的处置 SHALL 逐条按语义单元选择手法，MUST NOT 整文件删：仍有现行 owner 的条款改写（MODIFIED），条款整体无现行 owner 的移除（REMOVED），整能力已退役的标 superseded。标 superseded 的主 spec SHALL 保持既有体例——Purpose 下的退役备注说明退役事实与现行 owner，Requirements 只留一条「历史条款已退役」与一个指向现行 spec 的 Scenario，其中 MUST NOT 保留现行 SHALL/MUST 命令。

退役面 SHALL 按符号的实际定义与调用面界定，MUST NOT 按名字形态批量扩大：名字同族而归属不同的符号（一个属现行分页契约、一个属已退役重建路径）SHALL 分别处置。已退役的存储引擎包路径与仍在用的同名档位实现 SHALL 区分，后者条款保留。

主 spec 的结构 SHALL 保持 `# <capability> Specification`、`## Purpose`、`## Requirements`，每个 Requirement 含 SHALL/MUST 与至少一个 Scenario；主 spec MUST NOT 出现 change delta 的 `## ADDED/MODIFIED/REMOVED Requirements` 语法。机制细节（源文件名、调用形态、数字常量）SHALL 落在 Scenario 或长期文档，MUST NOT 落进 requirement 正文。

#### Scenario: 整能力退役后仍留现行命令

- **WHEN** 一份主 spec 标了 superseded，但其 Requirements 内仍含现行 SHALL/MUST
- **THEN** `python3 scripts/gates/check_concept_budget.py` SHALL 判红（superseded_spec_findings，`:815-839`），该批不得准出

#### Scenario: 同族符号被批量误删

- **WHEN** 退役重建路径时把名字同族的分页错误一并删除，而该错误仍被现行链分页与其契约示例消费
- **THEN** 该删除 SHALL 被拒——`memory/replay/projection.go:200` 与 `examples/contract/memory_replay/EventChain_example.go:19/:61` 是其独立消费面；只退役重建专属的错误与选项/报告类型

#### Scenario: 改写把机制细节写进 requirement 正文

- **WHEN** 一次转正把现行权威写成带调用括号的函数形态、源文件名或字节界数字，落进 requirement 正文
- **THEN** `python3 scripts/gates/check_spec_hygiene.py` SHALL 报新增违例；作者 SHALL 把细节移入 Scenario 或 `docs/wiki`，MUST NOT 为消红先改 `golden/runtime/spec_hygiene.json` 基线

#### Scenario: 仍在用的档位实现被顺手退役

- **WHEN** 退役已不存在的存储引擎包路径时，把同名但现行在用的分段存储实现的关闭/加载条款一并删除
- **THEN** 该删除 SHALL 被拒；只去条款中已零定义的分句子句，主体保留（`memory/ledger/segment_store.go:244` 是现行实现）

### Requirement: golden 记载与代码同步

golden 注册表中的说明性记载 SHALL 与其所登记的代码同向，包括键形、身份构成与机制归属的描述。当门禁只比对字面量而不比对说明文本时，说明文本的同步 SHALL 另有可复跑的负锚（残留检索），MUST NOT 以「门绿」声称记载已同步。

棘轮台账的历史抬升记录 SHALL 只追加勘误，MUST NOT 改写既有数值与历史条目；只有当导出面实测发生变化时，才按实测另抬并记理由。

#### Scenario: 键形说明落后于实现

- **WHEN** 注册表说明仍写单段槽位键形，而实现的键已含分区与槽位两段
- **THEN** 说明 SHALL 改写为两段键形（`golden/runtime/durable_truth.json:300` 对 `api/event/checkpoint.go:75-76`），前缀字面量登记值不动
- **AND** 负锚 SHALL 是残留检索——`scripts/gates/check_durable_truth_registry.py:460` 只比字面量，改前改后均绿，不足以证明同步；消费者锚为 `go test ./api/event -run '^TestCheckpointKeyNamesThePartition$' -count=1`（`api/event/checkpoint_test.go:43`）

#### Scenario: 兼容读法结论落台账

- **WHEN** 审计判定六端口常量仍是活的分派键、而 material 的兼容派生生产零消费
- **THEN** `golden/runtime/architecture.json:6` SHALL 以既有勘误体例追加该结论，辨明两者的主语差别，三个棘轮数与历史抬升记录逐字未变

### Requirement: 死生产者清零且覆盖不丢

无生产调用方的生产者 SHALL 删除，其编译期断言与只服务于它的伴生类型、错误与判定函数 SHALL 同批回卷。删除 SHALL 与退役其主 spec 条款同批原子落地，MUST NOT 先删实现后改 spec，也 MUST NOT 先改 spec 后留实现。

死生产者的测试锚 SHALL 先定性后处置：判据已由现行路径的孪生锚承载的，随机制退役并记明孪生锚；判据仍现行而立在被删函数上的，先迁移到现行路径再删函数，断言判据逐字保留。MUST NOT 整文件删而连带移走同文件内仍现行的锚，MUST NOT 削弱断言以迁就删除。活的操作员工具与现行档位实现 MUST NOT 列入死码。

#### Scenario: 删函数留下无覆盖窗口

- **WHEN** 一个被列为必须保留的现行幂等锚靠被删的重建函数建投影，而删除先于锚迁移
- **THEN** 该次序 SHALL 被拒；先改用现行恢复路径建投影（`assembly/run.go:2562` seedAnchoredReplay，`:2633/:2676` 调 RestoreProducts），保留「同链同窗口折出同组内容寻址产物键」断言，再删函数

#### Scenario: 孪生锚已存在仍整文件删

- **WHEN** 死锚的判据已由现行生产面孪生锚承载，作者据此整文件删除
- **THEN** 该删除 SHALL 被拒——同文件内仍有测量存在性锚（`memory/replay/fold_test.go:118`）；且死锚独有的 retained-ref 子断言随判定函数退役一事 SHALL 显式记明，MUST NOT 声称判据全等价（孪生锚见 `memory/replay/replay_budget_test.go:402`、`memory/replay/age_segments_test.go:506`）

#### Scenario: 活工具被误列死码

- **WHEN** 清理把分片根迁移函数列入死生产者，而它有正式的命令行入口
- **THEN** 该删除 SHALL 被拒（`memory/ledger/migrate.go:76`，入口 `scripts/migrate-kv/main.go:24`）

#### Scenario: 主 spec 仍 SHALL 已删函数

- **WHEN** 重建函数已删而主 spec 的冷启动只读重建条款仍在
- **THEN** 残留检索 SHALL 判红；该条款须与删除同批 REMOVED，其幂等条款须同批去掉被删函数分句（`openspec/specs/event-sourced-projection/spec.md:47-51`、`:156`）

### Requirement: 兼容读法退役须先审计消费者

兼容读法（为尚未迁移的声明方保留的派生路径）SHALL 先枚举全部消费者再裁退役，消费者按生产、公共契约示例、测试三分登记。测试 SHALL NOT 计入独立第二使用方；公共契约示例是否构成独立使用方，SHALL 按其演示的是公共 API 的合法可选声明形态还是仅为兼容分支自证来判定。

审计未结 SHALL NOT 先删。仍承担分派职责的声明键 MUST NOT 因「兼容」字样被整体退役。退役与保留两种处置属设计级分叉时，SHALL 上报裁定后再动手，并记明替代方案与未采用理由。

#### Scenario: 生产面已全部迁移而兼容分支仍在

- **WHEN** 全部生产 face 都同时实现了端口声明与 material 声明，兼容派生分支在生产路径永不进入，而公共契约示例仍只声明端口
- **THEN** SHALL 先出三分消费者表（生产 face 逐个带声明位置、契约示例逐个带门约束、测试 face 单列），再裁「把 material 声明升为必选并同批补示例」或「保留兼容读法并落勘误」；两案均 MUST NOT 退役仍用于分派的端口常量（`api/plugin/material.go:25-45`、`api/plugin/phases.go:214`）

#### Scenario: 把测试计为第二使用方

- **WHEN** 审计表以测试 face 的存在论证兼容分支有独立消费者
- **THEN** 该论证 SHALL 判无效；独立性判定只采生产与公共契约示例两类消费面

### Requirement: 判据与完成账 SHALL 双向对账

每条判据与它的测量、锚、反例、执行作业 SHALL 双向对齐：判据的每条子要求 SHALL 有承载叶与可运行的锚；锚 SHALL 由实际执行它的作业运行；反例 SHALL 由判据点名的断言杀死。对账 SHALL 以生产路径与运行产物为据，MUST NOT 以登记表自述、符号名相近或条款措辞推定。

登记表自述「尚未绑定锚」MUST NOT 充当已达成；未达的判据 SHALL 保持未达并登记到叶，MUST NOT 以删除要求、改写判据或放宽阈值换取门绿。绑定作业的判据 SHALL 核该作业是否执行该锚的包与选择器，MUST NOT 只核作业名存在。反例被判为未杀死、或由判据点名之外的断言先响时，该判据 SHALL 记为未证。

#### Scenario: 作业名存在但从不执行该锚

- **WHEN** 一条判据的作业列在一个不运行该锚所在包与选择器的作业上
- **THEN** 该绑定 SHALL 判错；判据须改绑到真正执行该选择器的作业，门不得因作业名存在而放行

#### Scenario: 判据无锚而登记表自述未绑定

- **WHEN** 一条判据的锚为空，登记表注记为「在锚出现前不受守护」
- **THEN** 该判据 SHALL 记为未达并进入待处置清单，MUST NOT 计入已达成

#### Scenario: 反例由别的断言先响

- **WHEN** 一个反例被杀死，但触发失败的是判据未点名的另一条断言
- **THEN** 该判据 SHALL 记为未证；杀死它 SHALL 是判据点名的断言

### Requirement: 计划余项 SHALL 逐条处置并给残留零证

计划中每一条未完成项 SHALL 有明确处置（删除、接线、改写、退役、上报）与它的现状证据；「待外部解锁」的项 SHALL 标为阻塞，MUST NOT 计入完成。删除行 SHALL 同时证明名字同族但归属不同的现行符号仍在位；接线行 SHALL 给出非测试、非编译期断言的生产调用方。测试对某能力的唯一构造 SHALL NOT 被计为该能力已接线。

#### Scenario: 以同族符号连带删除

- **WHEN** 退役一条已死路径时把同名族的现行符号一并删除
- **THEN** 该删除 SHALL 被拒；残留检索须证明现行符号仍在位

#### Scenario: 只有测试构造未接线能力

- **WHEN** 一份处置台账把某能力标为已接线，而它的构造只出现在测试中、装配路径零处
- **THEN** 该行 SHALL 判为未接线，MUST NOT 勾选

#### Scenario: 阻塞项被计为完成

- **WHEN** 一项因外部变更占用而无法处置，却被记为完成
- **THEN** 该记账 SHALL 被拒；阻塞项须单列并注明解锁条件

### Requirement: 交接与归档前验证 SHALL 闭证

跨变更的共用判据 SHALL 有唯一 owner：同一失配 MUST NOT 同时被两处认领，也 MUST NOT 两处都不认。合提的变更 SHALL 各自绑定自己的终态证据，MUST NOT 混用两个时点的结论。

归档 SHALL 在消费完成证据后进行；归档命令或直接移动目录绕过预检时，实际归档文件树变化 SHALL 仍由提交/服务端必需检查核验，无匹配证据的变化不得发布。领域delta SHALL 按能力和Requirement合并并拒绝冲突，主规格 SHALL 保持正式规格结构，不保留ADDED/MODIFIED等delta段；MUST NOT 跳过同步或校验。合并侧的必需检查属外部权限，未配置时 SHALL 如实报告为未生效，MUST NOT 声称已拦截。

#### Scenario: 归档跳过完成判据

- **WHEN** 归档只跳过确认提示，而完成判据的检查未运行或以非零退出
- **THEN** 无有效证据的归档变化 SHALL 在受控入口或实际提交/服务端合并处被拒；直接移动目录也需拒绝，只有归档前自觉运行一次检查不算完成接线

#### Scenario: 同一失配无人认领

- **WHEN** 一处呈现侧失配同时落在两个变更的边界上，两处都不登记归属
- **THEN** 该状态 SHALL 判为交接缺口，须在启动门前定出唯一 owner

#### Scenario: 必需检查未配置

- **WHEN** 合并侧的必需检查尚未配置，而汇报声称已验证拦截
- **THEN** 该汇报 SHALL 判为不实；须报告「未生效」并注明所需授权

### Requirement: 预算契约文档同步

`golden/runtime/window_bounds.json` SHALL 是容量、输出限、压缩策略与机制常量的唯一冻结登记表，其键集只减不增 [C7]。冻结集外新增登记项 MUST 同时在 `raises` 中登记，并携 `independent_need`（独立于该旋钮存在的需求）与 `counterfactual`（删掉谁会真的坏）两个非空字段；`memory`、storage、agent 声明段新增未登记的数值字段 SHALL 被门拒绝。门类教义（`check_window_bounds.py`）SHALL 与注册表一致，并 SHALL 拒绝决定 checkpoint 时机、封段或搬迁的未登记常量或键。`docs/GLOSSARY.md` 与主 spec SHALL 不再出现已删除的五个预算键与两个 checkpoint 节奏常量。

主 spec 中由 `config-surface-normalization` 转正的预算门乙条款 SHALL 由本变更显式 REMOVED 或 MODIFIED 取代。`orchestration`「契约守护」的历史 body MUST NOT 改写，只在其 Scenario 后附一段勘误指向 `request-budget-accounting` 现行权威。

#### Scenario: 未登记项与缺 counterfactual 均被门拒

- **WHEN** 一个提交向 `window_bounds.json` 新增登记项但没有 `raises` 登记或缺 `counterfactual`，或 `AgentSpec`/storage tier 声明新增 `int`/`int64`/`time.Duration` 字段而注册表无对应条目
- **THEN** `check_window_bounds.py` SHALL exit 非零并具名指出缺哪一项或指出字段路径

#### Scenario: 已删概念零残留

- **WHEN** grep 主 spec、`docs/GLOSSARY.md`、`docs/wiki` 与 `CHANGELOG.md` 中的五个已删键与两个节奏常量
- **THEN** SHALL 零命中（冻结归档、`check_window_bounds.py` 的拒绝词表、勘误段与回退说明除外——`CHANGELOG.md`/`docs/OPERATION.md` 记录删除与回退前置所必需的提及不算残留）

#### Scenario: 勘误不改写历史

- **WHEN** 核对 `orchestration`「契约守护」的 body
- **THEN** 其字节 SHALL 与本变更归档前一致，勘误 SHALL 以独立段落追加

### Requirement: godoc 与消费者文档预算键归位

预算字段归位后，生成 godoc（`docs/api/*.md`）SHALL 反映 AgentSpec 新字段名（`ContextWindow`/输出限字段），MUST NOT 残留 `OutputReserve`/`Params`。消费者文档（`CHANGELOG.md`、`examples/wechat-bot/README.md`、`docs/wiki/platform/org-hot-reload.md`）涉预算键处 SHALL 同步新键与派生语义。文档随代码走，脱节即修；冻结归档 MUST NOT 改写。

#### Scenario: 文档与 godoc 零残留旧键且反映新字段

- **WHEN** 归位落地后 grep `output_reserve`/`provider_context_window` 于 docs/ 与 examples/，并重生成 docs/api/*.md
- **THEN** 旧键 SHALL 零残留（冻结归档除外）；godoc SHALL 含 ContextWindow/输出限字段注释，MUST NOT 含 OutputReserve/Params
