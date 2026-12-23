// 这里的文件属于两个内核，由 scripts/build-kernel.sh 复制到官方源码中编译。
// 单独成为一个模块，使 weft 自身的构建与检查不包含它们。
module github.com/congwa/weft/kernels

go 1.27.3
