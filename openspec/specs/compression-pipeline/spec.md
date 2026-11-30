# compression-pipeline Specification

## Purpose

本规范定义压缩的判定、执行与恢复：判定与产物各成事实，未接消费方时行为等价，恢复从产物事实重建而不重新折叠。压缩消费是动态挂载的插件，老带历史综述的正文由模型产出、由产物事实定案，模型不可用时降级回折叠自己铸的机械有界正文。

## Requirements

### Requirement: 压缩的判定与执行各成事实

压缩 SHALL 分三段：producer 判定并提交 `compress.request`；consumer 读该 request 执行折叠并提交 `compress.product`；投影 SHALL 从 `compress.product` 恢复产物条目。

老带历史综述的正文 SHALL 由模型产出、由 `compress.product` 定案。模型语义综述与机械有界正文 MUST NOT 在同一材料上产出两个正文不同的产物；摘要提示词 SHALL NOT 携带固定字面界。摘要的字节控制随已删的声明键退出，机械摘要进入投影时仍受映射行截断。

摘要请求 SHALL 经会话 agent 的模型租约发出：agent 挂了租约时 SHALL 用租约在请求起手时的版本，SHALL NOT 绕开租约直取宿主贡献的模型；请求 SHALL 携带该 agent 声明的采样参数，只填请求自身未命名的项。无租约的装配 SHALL 回落宿主贡献的模型并同样携带声明采样。

三条降级 SHALL 保持且不阻塞折叠：会话 agent 无模型、请求失败或终态非完成、回答为空时，SHALL 保留机械有界正文，SHALL 记一行可检索告警，SHALL NOT 提交空正文或伪造正文。模型访问 SHALL 只在装配一侧发生；折叠引擎 SHALL 保持纯读，SHALL NOT 读声明层。

#### Scenario: 一次判定一次产物

- **WHEN** 判定产出一条 `compress.request`
- **THEN** 消费方 SHALL 至多提交一条同 request 的 `compress.product`，其键为产物负键、覆盖区间按原序

#### Scenario: 未接消费方时行为等价

- **WHEN** 宿主只接判定、未接消费
- **THEN** `compress.request` 照旧提交，产物不生成，投影呈现等价于无该机制时的现算结果

#### Scenario: 恢复不重折

- **WHEN** 重启恢复读到 `compress.product`
- **THEN** 投影 SHALL 以该事实的键与正文重建合成条目，MUST NOT 重新折叠；只有读不到 product 的 request 才视为未执行的判定

#### Scenario: 无模型或失败保留机械正文

- **WHEN** 会话 agent 无模型、摘要请求失败、终态非完成或回答为空
- **THEN** 消费方 SHALL 保留机械有界正文并记录可检索告警，MUST NOT 提交空正文或阻塞折叠

#### Scenario: 摘要模型产出经租约且带声明采样

- **WHEN** 会话 agent 持有模型租约并声明采样参数
- **THEN** 摘要请求 SHALL 使用请求起手时的租约版本，并携带该 agent 的声明采样参数；无租约时回落宿主贡献的模型并同样携带声明采样

### Requirement: 压缩恢复状态只陈述仍需继续的处理

压缩消费状态 SHALL 保留处理进度、未完成请求与避免重复处理所需的证明；已结历史 SHALL 由事实查询提供，SHALL NOT 仅因曾经处理过就全部复制进每次检查点。清减方案 SHALL 先通过乱序完成、旧身份再次到达与跨检查点回放的验证。

#### Scenario: 固定未完集合增加已结历史

- **WHEN** 未完成请求及当前有效产物相同而已结请求历史增长
- **THEN** 检查点恢复状态与生成成本 SHALL 按设计门确定的有效状态规模接受验证，不以删除历史事实减少成本

#### Scenario: 较晚请求先完成

- **WHEN** 后到请求已完成而先到请求尚未完成
- **THEN** 处理进度 SHALL 仍保留先到请求的执行义务，不能以最高序号覆盖它

#### Scenario: 旧请求身份再次到达

- **WHEN** 已有产物的请求再次被正常消费或恢复路径遇到
- **THEN** 消费者 SHALL 识别原产物，不重复调用模型并提交第二份产物

#### Scenario: 应用状态失败后取检查点

- **WHEN** 产物已提交而消费者状态尚未成功应用
- **THEN** 检查点 SHALL NOT 将该处理无声标成完成，后续推进遵守消费者失败语义
