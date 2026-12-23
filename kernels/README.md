# 内核一侧的适配器

这里的文件由 [scripts/build-kernel.sh](../scripts/build-kernel.sh) 复制进官方源码后编译，目录结构与各内核一致。`versions` 是默认使用的官方版本。

对官方现有文件的改动只有插入几行，写在脚本里：

| 内核 | 文件 | 插入 |
| :--- | :--- | :--- |
| mihomo | `adapter/parser.go`、`constant/adapters.go` | 识别 `type: weft`，以及它的显示名称 |
| sing-box | `include/registry.go` | 注册 `weft` 出站 |

这些适配器使用两个内核的内部接口，按 GPL-3.0-or-later 授权。**编译出的内核同时含有 GPLv3 与 PolyForm Noncommercial 的代码，只能自己使用，不能发给别人。**
