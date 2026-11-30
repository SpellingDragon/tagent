## MODIFIED Requirements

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
