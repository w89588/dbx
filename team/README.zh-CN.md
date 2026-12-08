# DBX Docker 团队控制台：开发预览

这不是可替换现有 DBX 的团队正式版。独立构建，不改上游桌面端，不读取现有 DBX 卷。默认只有账号与草稿；可单独配置独立 DBX 实例，以及团队共享的 MySQL 只读查询。仍不允许修改原生连接，不开放旧 DBX API 或 MCP。

## 本阶段已实现

- 空卷仅接受由 Secret 文件注入的初始口令，默认用户名 admin；没有通用密码或匿名设置路由。已初始化卷不再读取该文件。
- 管理员可创建成员、改角色、启停。角色包括管理员、编辑、只读。所有管理操作做服务端判定，不能撤掉最后一个启用的管理员；改角色、停用和自助改密会撤销旧会话。
- 每个用户使用由服务器生成的不可变 ID 作为草稿目录名，只从有效会话解析本人空间。管理员也不会通过这套 API 读到其他用户的草稿。角色为只读时不能修改草稿。
- 口令只存带随机盐的 PBKDF2-SHA256 摘要；会话随机且仅存令牌摘要，重启失效；请求原始站点校验、有限次登录、HttpOnly/SameSite Cookie，在 HTTPS 配置下也加 Secure。限流按实际连接地址，不信任客户端传入的代理头。独占数据卷保护同卷启动，多副本不在本阶段支持范围。
- 团队容器标准输出包含结构化审计事件，用于记录登录、登出、账号管理及已开放的个人空间操作。只写时间、操作者和目标空间 ID、动作与结果，不记录密码、Cookie、SQL 或返回数据。预览版未提供审计查询页或防篡改存储；留存由部署方的日志采集器负责。

## 本地容器验收

使用独立 Linux 测试机或现有 WSL Docker。生成仅测试使用的随机密码文件，保持在仓库外；Docker Secret 挂载文件应可由容器 UID 65532 读取，不得提交真实密码。设置 `DBX_TEAM_PASSWORD_FILE` 后，在此目录运行 `docker compose up --build -d`，浏览器打开 `http://127.0.0.1:4248`。此 HTTP 配置只用于本机测试。无需运行或替换现有 DBX，也不接 Docker socket。真实部署需再审查反向代理 HTTPS、可信网络和备份恢复；请勿将预览版暴露到公网。

```sh
go test ./...
go vet ./...
docker build -t dbx-team:local-control-plane .
python3 smoke_docker.py dbx-team:local-control-plane
```

容器测试创建独立临时名字和卷，仅绑定回环地址；结束后删除自己的容器和卷。覆盖 A/B 双用户、管理员无法越权查看私人草稿、团队权限接口、站点保护、最后一个管理员保护、禁止旧入口、撤销、重启持久化、同一数据卷只有一个实例。测试口令是临时生成的样本值。

## 独立 DBX 实例：仅开发验收

- 为每名用户新建一个 DBX Web 实例（以 v0.6.78 接口为基线）、专属数据卷和不同的强随机口令。由运维按账号管理里的空间 ID 绑定。不可复用现有正式卷、同一实例、同一个密钥或数据目录。两个地址的别名指向同一实例同样不允许；运维必须核对挂载卷。
- 后端只能由网关访问，不映射实例端口，不接入其他不可信容器所在的网络。HTTP 只允许在这种专用 Docker 网络内使用；跨主机使用 HTTPS。不要给工作实例配置公网入口、MCP 或跳过密码。
- 把部署机维护的 JSON Secret **只读**挂载到网关，将路径设为 `DBX_TEAM_WORKERS_FILE`，然后重启网关。格式为 `{"<32 位十六进制空间 ID>":{"origin":"http://dbx-alice:4224","password":"<独立随机口令>"}}`。不要把实际 Secret 放进 Git、镜像或 Compose 文件。不要挂载网关数据卷或 Secret 到工作实例。
- 公开入口只开放 `GET /api/team/native/connections`（ID、名称和数据库类型）、`GET /api/team/native/history`（最近 100 条的基本信息）、`GET/POST /api/team/native/saved-sql` 和 `GET/DELETE /api/team/native/saved-sql/{id}`。浏览器不接触连接配置、内部口令或会话，也不能选择其他空间。编辑或管理员只能写本人的空间，只读不能写；未绑定实例则拒绝，不回退到公共实例。历史只能读取现有记录。停用或改角色会拒绝旧会话的后续请求，不会回滚已在执行的操作。
- 验收命令：`python3 smoke_native.py dbx-team:local-control-plane t8y2/dbx:0.6.78`。需提前在本机加载两个镜像。脚本使用临时网络、账号和卷，不操作现有容器。
- 已用上游发布的 v0.6.78 Linux 镜像做过 A/B 双实例验收：两边用相同记录 ID 但不同内容，SQL、历史和连接摘要互不串读；管理员不能代读；切换为只读会撤销旧会话并禁止删除；重启工作实例后数据仍保留。网关只自动重试被旧会话拒绝的读取，不重放写入。

## 团队 MySQL 查询：独立于私人空间

- 默认关闭。运维在网关挂载只读的 JSON Secret，通过 `DBX_TEAM_MYSQL_SOURCES_FILE` 指定文件。对象的键是连接 ID；每条记录包含 `name`、`host`、`port`（字符串）、`database`、`username`、`password`。使用不同的专用数据库账号，不复用个人或管理员凭据。默认验证 MySQL TLS；只有专用隔离 Docker 网络才可显式设置 `private_network: true`。不要将 Secret 提交到仓库、构建上下文或镜像。
- 数据库账号必须只有目标库的直接 `SELECT ON database.*` 权限，不得有其他数据库权限、角色、委托授权或全局权限。应用以 [SHOW GRANTS](https://dev.mysql.com/doc/refman/8.4/en/show-grants.html) 和只读事务共同约束。此预览只接受字母数字库名，避免 MySQL [库级授权通配符](https://dev.mysql.com/doc/refman/8.4/en/grant.html) 扩大范围。可用独立发布库或专门的视图库缩小授权数据集，不要给敏感库整库授权。
- 管理员按账号与连接授予或撤销查询。管理员也没有默认查询权限。配置中的目标地址、库名或凭据账号发生变化时，旧授权不迁移；轮换同一账号的口令无需重新授予。浏览器不会收到数据库主机、用户名或密码。接口只收连接 ID 和 SQL，不接受请求指定主机或数据库。撤销拒绝后续请求及撤销后尚未授权交付的结果，不保证取消已经派发给数据源的语句。
- 单次最多 5 秒、200 行、64 列，查询只返回表格结果，超出输出体积上限会截断。不记录 SQL 或结果到审计，不接入个人 DBX 原生历史；前端单独呈现查询入口和授权入口。此阶段只验收 MySQL，不支持写权限、其他数据库、导入导出、MCP 和开通时自动分配工作实例。
- 独立复测：`python3 -B smoke_mysql.py dbx-team:local-control-plane mysql:8.4.13`。脚本用独立临时卷及合成数据，不连接现有数据库。
- Compose 部署可用 `docker compose -f compose.yaml -f compose.mysql.yaml up --build -d`。环境中提供 `DBX_TEAM_PASSWORD_FILE`、`DBX_TEAM_MYSQL_SOURCES_FILE` 和预先建好的专用 Docker 网络名 `DBX_TEAM_MYSQL_NETWORK`；基础 Compose 不会主动接入任何数据库网络。

### 单应用容器：新增和停用成员不中断其他用户

账号、个人草稿、私有 SQL 收藏和团队 MySQL 只读查询不依赖原版 DBX 工作实例。管理员增加成员后，新成员可以立即登录，无需重启团队容器或让其他成员重新登录。使用合成 MySQL 数据的冒烟测试会在已有成员的查询实际运行期间创建新成员，检查旧会话、查询结果及各自草稿。停用新成员会撤销其旧会话；重新启用保留原 ID 和草稿，不影响其他成员。这不等于完整的单容器团队版：原版 DBX 私有连接及原版查询历史仍依赖下节中的独立工作实例；预览的多容器开通流程仍需要运维应用 Compose 计划。

## 批量生成用户工作空间

先由团队管理员创建账号，从账号列表取得不变的空间 ID。在 Linux Docker 主机或 WSL 的 Linux 文件系统中生成新计划。以下是新部署的示例，扩容现有部署时必须保持原 Compose 项目名和原数据卷：

```sh
python3 provision_workspaces.py --out "$HOME/dbx-team-plan-1" "$OWNER_ID"
docker compose -p dbx-team -f compose.yaml -f "$HOME/dbx-team-plan-1/compose.workspaces.json" up -d
python3 provision_workspaces.py --reuse "$HOME/dbx-team-plan-1" --out "$HOME/dbx-team-plan-2" "$NEW_OWNER_ID"
docker compose -p dbx-team -f compose.yaml -f "$HOME/dbx-team-plan-2/compose.workspaces.json" up -d
```

- 生成器只写文件，不操作 Docker。每个 ID 有独立工作实例、数据卷和仅与网关相连的内部网络，不发布实例端口。只有运维能应用计划。增员保留旧凭据和数据卷，不删除旧空间；应用会使网关重启，用户需重新登录。
- 计划目录含凭据，不要提交 Git 或输出 Compose 展开配置。 生成的计划默认关闭原版工作实例的密码查看功能；已存在的工作实例需生成并应用更新后的计划才会生效。使用受控 Docker 主机；可访问 Docker Socket 的运维本身能读取容器环境变量。网关和工作实例都不挂载 Docker Socket。
- 当前上限 32 个实例；工作网络默认不通外部数据库。不要为方便给所有实例加同一个数据库网络或放开原生网页。利用新建空库运行 `python3 -B smoke_provision.py dbx-team:local-control-plane` 可验证扩容与隔离。

## DBX 团队工作台预览（可选）

未配置独立实例的账号可在「已保存 SQL」新建、查看、编辑和删除私有 SQL 文件。查看者只读，管理员也只能看到自己的收藏。收藏和草稿同存团队数据卷，按不可变账号 ID 隔离，不写入审计日志。每个账号最多 128 项、2 MiB 存储，每项 SQL 最多 32 KiB；修改和删除要求当前版本，防止旧标签页覆盖较新的内容。当前不支持团队容器内的 SQL 文件夹或绑定到原版私有连接。已有独立实例的账号继续使用原库；实例临时离线不会切换到本地库，配置或移除实例也不会自动迁移或合并两份数据。 退掉独立实例前须备份旧库并核对文件 ID、文件夹和连接绑定；本地收藏不能无损接收这些原版字段，请保留旧数据卷以便回退。

在「已保存 SQL」详情点击「在 MySQL 查询中打开」只会填入正文。必须手动选择已授权的数据源并点击执行；不会自动执行，也不修改原文件。离开查询栏目会清空编辑器和结果。「查询历史」只显示本人的原版 DBX 实例历史，团队 MySQL 的执行不写入该列表。

从仓库根目录按锁文件安装依赖，然后编译独立的 Vue 入口：

```sh
pnpm install --frozen-lockfile --ignore-scripts
pnpm exec vite build --config apps/desktop/vite.team.config.ts
```

将生成的 `team/workbench-dist` 放在 Docker 主机，以只读方式加到已有团队 Compose 计划。从 `team/` 目录运行，延用原项目名、初始密码文件和私有工作实例计划：

```sh
export DBX_TEAM_WORKBENCH_DIR="$PWD/workbench-dist"
docker compose -p dbx-team -f compose.yaml -f "$WORKSPACE_PLAN" -f compose.workbench.yaml up --build -d
```

- 工作台浏览连接、已保存 SQL 和查询历史，使用原版数据库图标、名称排序和 SQL 搜索匹配逻辑。原版私有连接只显示名称和类型，不作为查询入口。预览不加载原版全局存储，不读取浏览器旧缓存，退出或换号卸载界面。
- 新界面只调用团队浏览、私有 SQL 文件和 MySQL 只读查询接口；其他原版路由仍关闭。这不是原版全功能工作台，也不改变现有团队 API 的写入授权。不加载此 Compose 文件时保留简易控制台。
- 编辑成员可在自己的空间新建、修改或确认删除已保存的 SQL 文件，不执行文件里的 SQL。只读成员没有写入入口，服务端也会拒绝写请求。编辑与删除先校验打开时的文件版本，防止团队网关里的旧标签页重写新文件。此保护不覆盖运维直连原版 DBX 做的并发写入，也不改变旧 API 客户端可省略版本的兼容行为。
- 另加载前文的 `compose.mysql.yaml` 并授权后，「MySQL 查询」中可执行只读查询，以表格展示结果，区分 NULL 和空字符串。查询结果只在当前页面内存，切换标签、换号或刷新权限时清空。管理员撤销授权后，服务端会拒绝下一次查询；旧结果不做远程撤回。
- 静态文件只应来自当前提交的可信构建，运维不要挂载用户可写目录。

## 同一浏览器换号

- 退出、登录或修改密码会通知同源标签页重新校验会话。换号时清空页面中的草稿、查询结果与管理数据，忽略滞后的旧响应；返回页面时不使用旧账号的界面快照。
- 工作台请求绑定页面所属会话的非凭据标识。如果 Cookie 已由其他标签页更换，请求会在读写前被拒绝。标识不能用来登录，也不替代服务端的 Cookie 、账号和授权校验。
- 浏览器回归：仅对新建的本机测试容器，设置 `DBX_BROWSER_TEST_ORIGIN`、`DBX_BROWSER_TEST_PASSWORD` 和 `PLAYWRIGHT_CORE`，运行 `node smoke_browser.mjs`。可用 `CHROMIUM_PATH` 指定 Chromium。脚本创建两个测试账号，验证换号、滞后响应、后退/刷新和旧标签页写入拒绝。这只验证团队控制台，不代表已接入原版 DBX 工作台。

## 冷备恢复演练

从 `team/` 在有 Docker 和 Python 3.11+ 的 Linux 主机上运行 `python3 -B smoke_restore.py dbx-team:local-control-plane`。先准备当前网关镜像，以及 `t8y2/dbx:0.6.78`、`mysql:8.4.13`、`python:3.12-slim`。脚本不拉镜像、不接已有服务，只创建并清理随机命名的测试项目。它在同一 Docker 主机用不同 Compose 项目名和绝对路径模拟换机；测试数据库单独保留，不属于 DBX 备份。

恢复计划须同时包含网关卷、每个工作实例的数据卷、原始工作实例映射和继续使用的数据源配置。卷应在相关进程停止写入后备份，敏感配置应按秘密管理。以备份的映射调用 `provision_workspaces.py --reuse` 在目标主机生成新路径，不把重建同名用户当成恢复原空间。

启动恢复实例前，校验所有档案的完整性，并在恢复专用 Compose 覆盖文件里将网关与每个工作实例的数据卷声明为 `external: true`，`name` 指向确切的恢复卷名。缺卷应立即拒绝启动，不能让 Compose 生成空卷。首次恢复只使用新的目标卷，不覆盖在用数据卷。恢复后重新登录，核对不变的用户 ID、私有 SQL 和实际可用的授权；旧会话不随备份恢复。 演练另外通过隔离的测试网络，让恢复后的私有工作实例使用原有保存密码连接真实 MySQL；这不开放团队网页的私有连接入口。默认保存在工作实例数据目录的加密密钥随完整卷归档；使用外置 DBX_SECRET_KEY_FILE 或 DBX_SECRET_KEY 时，需单独保护并恢复对应密钥，实例登录口令不能替代它。脚本不是生产备份或恢复工具，也不涵盖数据库备份、物理换机及灾备切换。

## 正式版的技术边界与开发顺序

设计见 [DBX Web / Docker 多用户与 RBAC](../docs/DBX-Web-RBAC.md)。现有 Web 代码使用单 AppState、全局注册器与后台执行器，不能只依赖前端切换目录。多个独立实例是验证真实数据隔离的开发方案，尚不等于一键开通完整工作区的生产方案。接下来接入连接仓库和原版工作台，分开实现个人与团队连接。共享连接必须按连接/组和动作显式授权，凭据只在服务端使用，管理与数据访问单独审计。按查询→导出/传输→CLI/MCP 顺序开放；未接入权限控制的路由保持关闭。
