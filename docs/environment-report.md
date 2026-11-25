# 环境准备执行记录

日期：2026-11-11。状态：开工准备与基础兼容性检查已通过；业务应用尚未实现。以下均为本轮实际执行结果，未调用付费模型接口。

## 工具与服务

| 项目 | 实际结果 |
| --- | --- |
| Go | 项目内便携版 go1.27.4，SHA256已校验，版本命令通过 |
| FFmpeg / ffprobe | 项目内9.0.2 essentials，两条版本命令通过，归档SHA256已校验 |
| Python | 本机3.14.6；依赖隔离在项目.venv |
| Node / npm | 本机v24.16.0 / 11.13.0，版本命令通过；前端应用尚未搭建 |
| Docker | Desktop已启动，Engine28.5.1，Compose2.40.3；Docker可用内存约7.6GiB |
| MySQL | 容器healthy，主机13306，初始化24张表成功 |
| Redis | 容器healthy，显式加载JSON/Search，AOF与noeviction配置已提供 |
| Milvus | v3.0.5，healthy，API端口19530/健康端口9091 |
| MinIO / etcd | healthy；应用video-assets桶已创建 |

所有主机映射绑定127.0.0.1。服务保持运行，便于下一步开发；`scripts/infra.ps1 -Action down`可停止并保留数据。

## 已执行检查

| 检查 | 结果 |
| --- | --- |
| OpenAPI规范与内部引用 | PASS：23个路径、28个操作、30个Schema |
| 事件/评测JSON Schema、8条合成用例与参考时间 | PASS |
| Compose解析、端口绑定、服务依赖、文档链接 | PASS |
| Python脚本编译 | PASS |
| Go模块下载与校验和 | PASS：go.mod/go.sum已记录 |
| MySQL实际初始化 | PASS：24张表 |
| MySQL片段时间CHECK、幂等唯一约束 | PASS：非法数据被拒，合成事务已回滚 |
| RedisJSON、Search命令 | PASS |
| RedisSaver真实写入/读取/删除检查点 | PASS；临时thread已清理 |
| Go Asynq真实入队与执行 | PASS；独立临时队列已清理 |
| Milvus建集合/插入/搜索 | PASS：4维合成向量命中；临时集合已删除 |
| 对象存储桶 | PASS：应用桶与Milvus内部存储逻辑分离 |

本次安装：FastAPI0.162.4、LangGraph1.2.20、langgraph-checkpoint-redis0.5.2、redis Python客户端8.1.0、PyMySQL1.2.4。完整Python安装结果见requirements-dev.lock.txt，实际镜像摘要与工具下载哈希见deploy目录锁文件。Compose已按实际镜像摘要固定。

## 发现并修正

1. Go/FFmpeg不在原PATH：安装到项目.tools并提供activate.ps1，不修改系统PATH。
2. Docker最初没有运行：启动已安装Desktop，并用项目专用CLI配置连接Linux Engine。
3. Windows拒绝绑定3306：本项目主机映射改13306，容器内仍3306。
4. Redis基础镜像包含模块但默认命令未加载：增加redis.conf显式加载rejson/redisearch。修正烟测使用redis-cli -e，防止错误消息伴随0退出码造成假通过；随后完成真实RedisSaver读写验证。

## 后续实施需要的输入

- 模型供应商、Base URL、模型名、API Key在本地.env配置；当前为空，准备期不需要真实模型。
- 模板Embedding维度1024仍为占位，选择真实Embedding后确认维度并创建对应集合。
- 真实授权视频和人工标注将在开发中积累；当前8条合成用例只验证链路与格式，不代表系统准确率。
- 命名锁/执行围栏、跨存储补偿、租户隔离、取消恢复、完整多Agent等业务正确性，待实现后按acceptance.md验收。当前兼容性烟测不能替代这些检查。


