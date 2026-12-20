# verdict-lattice-and-scoped-approval：03-verdict-lattice-and-scoped-approval

#### Scenario: 纯化 api/plugin 移除单模块特权端口与 MetaHold 前缀，确立 {Allow < Hold < Deny} 全序格 ComposePre 与双模块共享 ModelObserver [C5]
- 当 以任意顺序组合返回 Allow、Hold、Deny 的多个 PreHook 运行 ComposePre，或挂载注册了 ModelObserver 的多个 Bundle 运行 NewFlow
- 则 api/plugin 不含任何 PartitionID/InjectInput/QueryFacts 单模块字段与 MetaHold 前缀 常量，[Allow, Hold] 与 [Hold, Allow] 折叠结果恒等为 VerdictHold 且后续钩子返回 Deny 时恒吸收为 VerdictDeny，ModelObserver 按挂载序广播完整 ModelObservation

#### Scenario: 执行核 Loop 单点经受围栏会话级 ApprovalBook 结算 VerdictHold 与风暴熔断、消除 Meta[risk] 后门与双写审计并回卷 delegate/fuse 死代码 [C6]
- 当 governance 命中 hold（含上游试图注入 Meta[risk]=low）流经 Loop 建单、外部批准后重入执行，两会话并发触发同参数批量风暴熔断，或请求完成/取消触发 RequestHook 与 ModelObserver 及 reflection 会话产出输出
- 则 Meta[risk]=low 无法绕过风险规则，Loop 在 durable.Session(inv.Address) 受围栏建单且仅写唯一一条等级完整审计记录（未绑账本则 fail-closed 转 Deny），批准重入直接解封执行，风暴熔断跨会话零串单，reflection 输出零外部 delivery_owed，FactObserver 携带真实 Seq/PayloadSHA256 单次触发且 delegate/fuse 死代码已物理移除
