# 每日用量卡

移植自 [magpie 的 day-card](https://github.com/magpie-community/plugins/tree/main/packages/day-card)。页面仍是一张 AI 账单小票：纸色、墨色、撕边、等宽字体、背景图案和四张风景都沿用原来的绘制。按钮尺寸和背景菜单也按原页面排，只是颜色改接 AxonHub 的主题变量。小票本身不随明暗主题变色。副标题是「经 AxonHub 路由」。移植说明写在这里和源码注释里，不印在小票上。

头部可以在每日、每周、每月之间切换。周按 ISO 自然周，从周一 00:00 到周日 24:00；月就是日历月。切换后导航、日期菜单和小票上的连续使用、对比均值都会跟着换单位。

周期旁的下拉菜单决定小票按什么分组，费用从高到低排列：

- **API KEY / 模型**（默认）：每把 Key 下面列出它调用的模型。未挂到 Key 上的用量合成一行「未关联 API KEY」。
- **供应商 / 模型**：按 AxonHub 渠道列出费用和模型。同一家供应商配置了多个渠道时，每个渠道单列一行。
- **模型**：同一模型在所有 Key 和渠道上的费用合并为一行。

## 数据都在服务端加总

页面不拉取 usage log，也不自己把 token 和费用加起来。AxonHub 的用量分析已经按维度 `GROUP BY`：

- `analyticsOverview`：所选周期的请求数、输入、缓存、输出和费用
- `analyticsDailyStats`：最近 400 个日历日，用来算连续天数、对比日均，以及日期菜单；周/月的连续周期和菜单数字由这些日数据在页面里折叠
- `analyticsDimensionStats`：按所选维度（`apiKey`、`channel` 或 `model`）汇总，小票显示费用最高的 8 组。

按 Key 或渠道查看时，页面把各组的模型查询合并成一次请求，用 `apiKeyIDs` 或 `channelIDs` 过滤，每组最多显示 5 个模型。单独按模型查看时，直接查整个周期的模型汇总，不受前 8 把 Key 或前 8 个渠道的限制。

日期边界用系统设置里的时区，和用量分析页是同一套日历。费用已经是系统货币，不再做汇率换算。Prompt token 里含有缓存部分，页面把它拆开，避免小票上的总量把缓存算两次。

`read_requests` 只用来取两个计数：失败请求的 `totalCount`，以及没有价格的 usage log 的 `totalCount`。查询不取 `edges`。没有这项权限时，小票不画错误行。

## 权限

- `read_dashboard`：用量分析。没有它，小票没有数字
- `read_settings`：系统时区和货币。没有它，日期改用浏览器时区，费用按 USD 显示
- `read_requests`：失败次数，以及没有价格的次数

背景选择写在本插件的 KV（`background`）。保存需要当前用户有 `write_plugins`。没有这项用户权限时，选择只在这次打开里有效。

## 打包

按 [插件目录说明](../../README.md) 安装打包器，然后在 AxonHub 仓库根目录运行：

```sh
pack-plugin plugins/community/day-card -o /tmp/day-card.axplugin
```

在 AxonHub 的 PR 中递增 `manifest.json` 版本。合并到 `unstable` 后，AxonHub 向 [axonhub-plugins](https://github.com/looplj/axonhub-plugins) 发送事件，由那边检出这个提交并打包发布。

## 安装

用 Owner 账号在「插件」页上传 `.axplugin`，授予上面的权限后启用。侧栏入口是「每日用量卡」，地址是 `/plugins/local.day-card/pages/day`。

「复制图片」优先把 PNG 写入剪贴板。用 HTTP 访问或浏览器不允许直接写入时，页面会尝试把图片作为富文本复制。如果目标应用粘贴不出图片，请右键点击小票，选择「复制图片」，或点「保存 PNG」。

## 测试

```bash
node --test day-card.test.mjs
```
