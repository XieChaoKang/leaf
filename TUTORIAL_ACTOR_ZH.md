# Player Actor 分片路由（业务无感）

本文档说明如何在 Leaf 中开启“按玩家 ID 分片”的路由执行模型。

## 目标

- 同一玩家消息：按玩家 ID 固定分片，顺序消费
- 不同玩家消息：落到不同分片并行处理
- 业务层：只声明“同步消费/异步消费”与玩家 ID 提取函数

## JSON Processor 用法

```go
import (
	"leaf/network/actor"
	jprocessor "leaf/network/json"
)

var Processor = jprocessor.NewProcessor()

func init() {
	Processor.EnableActorRouting(actor.Options{
		Shards:    128,  // 分片数
		QueueSize: 2048, // 每分片队列长度
	})

	Processor.RegisterWithRoute(&C2GSLogin{}, jprocessor.RouteOptions{
		Router:      game.ChanRPC,
		ConsumeMode: actor.ConsumeSync,
	})
}
```

## Protobuf Processor 用法

```go
import (
	"leaf/network/actor"
	pprocessor "leaf/network/protobuf"
)

var Processor = pprocessor.NewProcessor()

func init() {
	Processor.EnableActorRouting(actor.Options{
		Shards:    128,
		QueueSize: 2048,
	})

	Processor.RegisterWithRoute(&pb.C2GSBagUseItem{}, pprocessor.RouteOptions{
		Router:      game.ChanRPC,
		ConsumeMode: actor.ConsumeSync,
	})
}
```

## 同步/异步消费说明

- `actor.ConsumeSync`：在玩家分片 actor 内串行执行，适合修改玩家核心状态的消息。
- `actor.ConsumeAsync`：在分片内快速出队后异步执行，默认不保证同玩家请求顺序，适合查询/展示类或可并发容忍场景。
- `IDExtractor` 为空时，默认使用 `actor.DefaultPlayerIDExtractor`，会按约定从 `userData` 提取玩家 ID：
  - `userData` 实现 `PlayerID() (int64, bool)`
  - `userData` 为数字类型（`int/int64/uint64...`）
  - `userData` 实现 `UserData() interface{}`，并继续递归提取（常见于 `gate.Agent`）

建议默认用 `ConsumeSync`，对慢逻辑再逐步转 `ConsumeAsync`。

## 执行路径（关键语义）

开启 actor 路由后，消息执行分两条路径：

1. **命中 actor 路由（可提取到 playerID）**
   - 消息会投递到 `playerID` 对应分片队列
   - 最终通过 `chanrpc.Server.ExecByID(...)` 直接执行注册的协议处理函数
   - **不会回到 `module.Skeleton` 的全局 `ChanCall` 队列**

2. **未命中 actor 路由（提取不到 playerID 或未启用）**
   - 保持兼容旧行为：`msgRouter.Go(...)` -> `module.Skeleton` -> `chanrpc.Exec(...)`

这意味着：只有命中 actor 的消息，才具备“同玩家分片调度”的执行语义。

## 协议注册建议

- 写操作（下注、扣费、订单创建、结算、状态变更）：`ConsumeSync`
- 读操作（列表、记录、配置、公告、活动展示）：`ConsumeAsync`
- 跨玩家共享状态写操作：即使 `ConsumeSync`，也建议保留数据库版本号/CAS 作为最终一致性保护
