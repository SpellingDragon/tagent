# Proposal: 02-plugin-material-convergence

## Why

M2: 插件 Material 单一契约收口与 Port() 双轨退役：将 api/plugin.Instance 收口为 Name() + Material() 单一契约，删除全仓生产插件及范例中的冗余 Port() 兼容双轨

## What Changes

- `02.201`：将 api/plugin.Instance 收口为 Name() 与 Material()，删除 compatMaterialOf 双轨并更新同包骨架断言与契约范例
- `02.202`：删除全仓生产插件及测试替身上的冗余 Port() 方法并通过 Boot 挂载目录校验

## 边界与依赖

- 依赖：无
- 被依赖方：03-tail-dynamic-context
- 接口面：api/plugin.Instance / api/plugin.NewFlow / assembly.Boot
- 禁止：禁止保留 Port() 兼容读取分支或默认策略推导、禁止 api/plugin 反向依赖 assembly
