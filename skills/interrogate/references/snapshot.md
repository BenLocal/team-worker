# 固定评审输入

在 daemon 能访问源仓库和临时目录的机器上执行。用每轮新建的目录存放输入与证据，目录建在被评审仓库之外。确认采集时源工作区处于稳定状态。采集过程中发生了改动时，重新采集整份快照。

## 记录提交和工作区内容

以下命令在 Bash 中执行。将 `source_repo` 设为源工作区根目录，`head_ref` 设为实际要执行的提交或引用，`tracked_paths` 设为用户指定的仓库相对路径。整个仓库都在范围内时，使用 `tracked_paths=()`。比较起点用于审阅 diff，下面的 `head` 用于创建执行副本。

```bash
set -e
run_dir=$(mktemp -d)
head=$(git -C "$source_repo" rev-parse --verify "${head_ref}^{commit}")
printf '%s\n' "$head" > "$run_dir/head"
```

只评审已提交版本时，这个 SHA 就是快照标识。范围包含当前未提交改动时，把 `head_ref` 设为源工作区的 `HEAD`，并在同一段 Bash 继续执行下面的命令。

```bash
git -C "$source_repo" --literal-pathspecs diff --binary --full-index \
  --no-ext-diff --no-textconv --no-renames --no-color \
  --src-prefix=a/ --dst-prefix=b/ "$head" \
  -- "${tracked_paths[@]}" > "$run_dir/changes.patch"
git -C "$source_repo" --literal-pathspecs ls-files --others --exclude-standard \
  -z -- "${tracked_paths[@]}" > "$run_dir/untracked-candidates"
```

从候选列表里选出范围要求的新文件。把它们的仓库相对路径逐项放入 Bash 数组 `untracked_files`。默认跳过忽略文件和环境凭据。子模块或嵌套仓库的改动需要按各自的 Git 仓库采集。确定新文件清单后，执行下面的命令生成归档和快照标识。

```bash
if (("${#untracked_files[@]}" > 0)); then
  printf '%s\0' "${untracked_files[@]}" > "$run_dir/untracked-files"
  tar -c -f "$run_dir/untracked.tar" -C "$source_repo" --no-recursion \
    --null -T "$run_dir/untracked-files"
fi
git hash-object "$run_dir/changes.patch"
if [[ -f "$run_dir/untracked.tar" ]]; then
  git hash-object "$run_dir/untracked.tar"
fi
```

本轮范围含未提交改动时，用提交 SHA、补丁哈希和归档哈希（如有）共同标识快照。补丁保留暂存和未暂存改动合在一起后的文件内容。

## 创建执行副本

每次把 `seat` 设为一个新目录名，例如 `reviewer-a`、`reviewer-b` 或 `verify-1`，执行同一组命令。使用同一份补丁和归档。任一步失败就停止向该目录派单，修好输入后用新目录重试。

```bash
review_dir="$run_dir/$seat"
git -C "$source_repo" worktree add --detach "$review_dir" "$head"
if [[ -s "$run_dir/changes.patch" ]]; then
  git -C "$review_dir" apply --index --whitespace=nowarn "$run_dir/changes.patch"
fi
if [[ -f "$run_dir/untracked.tar" ]]; then
  tar -x -f "$run_dir/untracked.tar" -C "$review_dir"
fi
git -C "$review_dir" rev-parse HEAD
git -C "$review_dir" status --short
```

派单前核对打印的 HEAD 和文件清单。评审报告和脚本放在各自工作区旁的证据目录。Leader 从同一份输入另建复验副本；一条复现会改变状态时，后一条用新的复验副本。
