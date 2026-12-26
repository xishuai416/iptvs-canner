# iptvs-canner (Go)

从多个 GitHub 直播源仓库按 **git commit** 拉取近期更新的 M3U/M3U8/TXT 文件，解析、去重，同时输出两份订阅：

- `output/live_all.m3u`：**未测速筛选**，保留所有上游去重后的 URL（同频道的多条备用线路也全部保留，全量基准）
- `output/live.m3u`：**测速筛选后**，每个频道只留一条活着且延迟/速率最优的线路（本地 Docker 带 `-probe` 时生效）

> 测速校验采用「真实可播」标准：对 HLS 会依次尝试多个子清单与媒体分片并校验 TS/MP4/FLV/AAC 魔数，校验 AES-128 密钥可取，排除 `SAMPLE-AES` DRM、AV1/VP9 编码、`#EXT-X-ENDLIST` / `VOD` 短循环列表（图片台、音乐轮播、无信号占位）和纯音频 `CODECS`（无视频的电台/音乐流）。`ffprobe: true` 时，在 HTTP 探测结束后独立做一轮 ffprobe 实际解码校验（`ffprobe_workers` 控制并发，默认自动取 `workers/4`，范围 16–48），确认存在受支持视频轨（h264/hevc/mpeg2/mpeg4 且 ≥320×180），过滤「能连上但播放出错」的流；未安装 ffprobe 的环境会自动跳过该项。

> 注意：GitHub Actions 与本地 Docker 均默认开启 `-probe` 测速，`live.m3u` 为筛活版，`live_all.m3u` 为未筛选全量版。runner 在境外，筛活结果反映的是 runner 网络；想要最贴近实际观看环境的结果，仍推荐本地 Docker（`docker compose up -d`）。`report.json` 的 `probe` 字段确认本轮是否测速，`channels` 与 `all_channels` 的差值即筛掉的数量。

另附 `live.txt` / `live_all.txt`、`changes.md`、`report.json`，并记录每个仓库的 commit SHA 与频道集合，实现动态增删。

纯 Go 标准库实现，无第三方依赖；git 操作直接调用 `git` CLI（浅克隆 + `--filter=blob:none` 部分克隆 + 按需 restore）。

## 工作流（预编译二进制，runner 不编译）

1. **Release 中提供预编译二进制**：`iptvs-canner-linux-amd64`、`iptvs-canner-linux-arm64`、`iptvs-canner-windows-amd64.exe`（见 `dist/` 或 Releases 页面）。
2. **`merge.yml` 定时运行**：从 Release `v1.0.0` 下载 `iptvs-canner-linux-amd64`，直接执行 `-no-probe`（runner 在境外，不做测速），自动 commit `output/` 与 `state/`，并发布 GitHub Pages。
3. **本地 Docker 运行**：`docker compose up -d`，容器内 `-probe` 从你的网络逐条测速，只保留活着且最快的线路，每 6 小时循环一次。

## 快速开始（本地 Docker）

```bash
docker compose up -d
docker compose logs -f
```

订阅地址（由你自己部署的本地服务提供）：
```text
http://<Docker主机IP>:8080/...   # 也可直接把 ./output/live.m3u 挂到任意静态服务器
```
> 本镜像不内置 HTTP 文件服务；可直接把 `./output/` 挂载给 Nginx / Caddy / 群晖 Web Station 提供订阅链接。

## GitHub Actions 部署

1. Settings → Actions → General → Workflow permissions 设为 **Read and write permissions**。
2. 若要发布 Pages：Settings → Pages → Build and deployment → Source 选 **GitHub Actions**，并在 Settings → Secrets and variables → Actions → Variables 新建 `ENABLE_PAGES=true`（未设置时跳过 Pages 发布，方便先手动测试合并流程）。
3. **手动测试**：打开 Actions → *Merge IPTV Repos (Prebuilt Binary)* → **Run workflow**，可填：
   - `repos`：只测某几个源，如 `vbskycn,ChinaIPTV`（留空为全部）
   - `max_urls`：限制测速 URL 数（如 `100`）
   - `depth`：浅克隆深度（默认 40）
   - `release_tag`：二进制版本（默认 `v1.0.1`）
4. 若修改了 Go 代码并打 tag `v1.0.x`，`release.yml` 会自动交叉编译并上传新二进制到 Release；`merge.yml` 默认下载 `v1.0.1`，可在手动触发时通过 `release_tag` 指定其他版本。
5. 自动更新频率：每 6 小时（北京 03:17 / 09:17 / 15:17 / 21:17），Pages 订阅：
   ```text
   https://<用户名>.github.io/iptvs-canner/live.m3u       # 测速筛活版（本地 Docker 生成）
   https://<用户名>.github.io/iptvs-canner/live_all.m3u   # 未测速全量版
   https://<用户名>.github.io/iptvs-canner/changes.md
   https://<用户名>.github.io/iptvs-canner/report.json
   ```

## 自动更新国内可达列表（live_cn.m3u）

`live-cn.yml` 每 6 小时（比 `merge.yml` 晚 30 分钟，北京 08:47 / 14:47 / 20:47 / 02:47）从**国内自托管 runner** 下载 Release 预编译二进制，对最新的 `output/live_all.m3u` 执行 `-probe-file` 测速，自动提交 `live_cn.m3u` / `live_cn.txt` / `report_cn.json`。

在你的国内机器/NAS 上注册 runner 并打 `cn` 标签：
1. GitHub 仓库 → Settings → Actions → Runners → **New self-hosted runner**（Linux，x64 或 ARM64）；
2. 按页面提示下载并配置，末尾加标签：
   ```bash
   ./config.sh --url https://github.com/xishuai416/iptvs-canner --token <TOKEN> --labels cn
   sudo ./svc.sh install && sudo ./svc.sh start
   ```
3. 手动触发 *Update China-Reachable live_cn* 验证；ARM 机器在 Run workflow 时把 `arch` 选 `arm64`。

> 若没有国内自托管 runner，也可用本机 `docker compose up -d` 或手动跑 `-probe-file` 更新，不要把 `live-cn.yml` 改为 `ubuntu-latest`（境外 runner 测出的结果不代表国内可达）。

## 配置

`config/repos.json`：上游仓库列表，支持 `enabled`、`priority`、`branch`、`max_file_age_days`、`include`/`exclude` 正则。`max_file_age_days` 依据 `git log --since` 筛选近期实际改动过的列表文件，自动排除陈旧静态文件。

`config/settings.json`：
| 字段 | 默认 | 说明 |
|---|---|---|
| `depth` | 40 | 浅克隆深度（决定 `git log --since` 可见历史） |
| `probe` | true | 是否逐条 HTTP 测速；runner 用 `-no-probe` 关闭 |
| `workers` | 64 | 并发测速数 |
| `probe_timeout` | 5 | 单条超时（秒） |
| `probe_bytes` | 16384 | 探测读取字节数 |
| `max_urls` | 20000 | 最多测速的 URL 数 |
| `epg_url` | CCSH e.xml.gz | 写入 M3U 头部的 EPG 地址 |
| `exclude_url_patterns` | `\.mp4($|\?)`, `bdstatic\.com`, `kwimgs\.com`, `iesdouyin\.com`, `cloud\.video\.taobao\.com`, `live\.ottiptv\.cc/`, `live\.metshop\.top/(huya\|yy)/`, `cdn\.adultiptv\.net/` | URL 正则黑名单（作用于两份输出）。这些域名/后缀基本是点播/轮播伪直播（含 `cdn.adultiptv.net` 的点播频道）；`.php`（`playlist.php?id=...`、`videojs.php?id=...`）和 `streamlock.net` 等直播流默认保留 |
| `exclude_group_patterns` | `^blacklist$`, `点播`, `轮播`, `电视剧🔁` | 按 `group-title` 正则黑名单，排除上游黑名单及明确标注点播/轮播的分组；直播类分组（含 `XXX` 中的直播流）不受影响，死链由 `-probe` 筛掉 |

## 命令行

```bash
./iptvs-canner -h
./iptvs-canner -repos ChinaIPTV,vbskycn -no-probe   # 只测指定源
./iptvs-canner -probe -workers 80 -interval 6        # 本地常驻：测速 + 每 6 小时一轮
./iptvs-canner -max-urls 100 -probe                  # 快速试跑
# 只在本机对已有全量列表测速，生成国内可达的 live_cn.m3u（不 git clone）
./iptvs-canner -probe-file output/live_all.m3u -out output
# 诊断单个链接为什么播放不了（会检查主清单、子清单和第一个媒体分片）
./iptvs-canner -check-url "https://example.com/live.m3u8"

```

## 动态增删原理

每次运行把各仓库的 `HEAD` commit SHA 与最终频道集合写入 `state/state.json`。下次运行：
- SHA 变化 → 该仓库标记为更新，并按 `git log --since` 重新读取近期变更的 m3u 文件；
- 对比新旧频道集合 → 输出 `output/changes.md` 的新增/移除列表；
- 全量重算合并结果，避免逐条 diff 在文件删除/重命名、签名 token 刷新时产生幽灵残留。
