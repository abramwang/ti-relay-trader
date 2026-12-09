# OC 与 Relay 职责收敛执行清单

日期：2026-11-18，Asia/Shanghai。发送方：Relay；接收方：OC。

## 当前安排（2026-12-09）

用户确认飞泰券商测试全部通过，不再重复测评或追加取证。OC/Relay 保留已完成的适配、可靠转发、收件和终端能力；等正式 CTP 账户与环境到位，再按[生产整合路线图](ROADMAP.md)核验实际账户与部署差异、接入正式终端。下方旧版故障及“下一项”只作历史追溯，不据此重新启动测试、清状态或改变权限；生产资金风险、稳定性和上线操作仍单列，职责边界不变。

## 12月8日UTC正常重启自动接续已启用

用户明确：完全匹配的正常重启无需OC人工回签。23:34 UTC已将本轮源码用于独立TEST后端PID2809666及收件器PID2809665；下面23:19的手工恢复及旧“自动接续尚未实现”说明是历史时点。生产API/worker不动，无迁移、OC操作、结算或柜台命令。

- 普通OC每日启停仍自动跟随真实新session/代次/TradingDay，不每天修改目标配置，不复用昨日ready。
- 托管收件配置增加可选`auto_reconcile_redis_restart=true`，默认false，只能配合两类已登记命令投影同时启用；当前飞泰独立TEST已开启。收到明确运输绑定变化后先停止两条收件及健康许可，再复用既有维护事务，核对固定来源、路由、epoch/两组、全部已收原文及已发布命令、owner/cursor。只在Redis run变化且证据连续时更新PG并续收，不写Redis或重发命令。
- 终端、报撤目标解析和连接日志只跟随PG已提交的同范围转换证明，不从任意首条心跳或新run_id学习可信来源。原清单/服务启动配置保留；接收器下次启动从已核验绑定继续，无需同步改文件。维护提交本身不授予交易能力，新鲜心跳、实际结算状态、原交易权限及正常接收健康仍分别检查。
- 丢失/变更原文、不同epoch/组/来源、执行发布未知、占用冲突、PG/投影失败继续停止，不用自动接续掩盖。网络读故障沿原有有界退避处理；Unix socket重启时仅实际dial/ENOENT按连接暂不可达处理，不把一般缺文件或数据库错误改成可重试。
- 仍有60秒连续性核验预算及既有转换链/历史保留边界，不宣称任意数据量、Redis误删或未收历史缺口可自动修复。生产收件没有启用此TEST功能，也不在现场主动重启Redis取证。

验证：`go test ./... -count=1`及相关`go vet`通过；隔离PG/Redis的接续、原会话回报及反例race回归22.431秒通过；补齐终端新目标/连接日志后，真实隔离Redis正常停止重启、缺原文、改epoch、未知发布、未启用自动模式等测试连续两轮通过（22.013秒）。原配置重新启动接收器无需重复核验，且无新心跳时仍不能取得报单目标。首次补验暴露Unix socket停机间隙未分类、合成心跳误用UTC格式，分别补了精确网络分类及修正夹具时间；没有放宽业务心跳编码或跳过反例。

部署配置及日志在`.runtime/feitai-test/recovery-20261208T2320Z/capture-auto.json`、`worker-auto.log`、`backend-auto.log`，私有材料不入Git。公网已确认收件running/ready、持续报撤授权true，新a9ad会话自动识别。当前仍为`settlement_not_confirmed/query_scheduler_busy`、报撤false，这是OC实际运行异常；其核查不是正常重启审批，不要求重新传run_id/session或再次确认结算。

## 12月8日UTC重启后不可报单排查

本节观测时间使用UTC，原始心跳的`+08:00`时间与柜台TradingDay保持原值。用户通知OC已重启后，Relay仅读取Redis/PG及终端，随后恢复自身TEST接收；未操作OC、确认结算、查询柜台、报撤或切换生产。

### 两处独立阻断

- TEST Redis实际run_id由`84d6e0d7e2af3e3827367cab0f9d8476796a8bf7`变为`20dc0e0f9a4cbef94b60a9fe9f57d5147f9f77ca`；23:16 UTC实测uptime1448秒，表明Redis实例也重新启动，并非OC换session导致run_id变化。原Relay收件器22:51:47 UTC因`source_epoch_or_group_changed`停止；终端返回`source_changed/relay_capture_unavailable`，但报撤授权及持续授权本来就是true。
- OC新会话`ctpproc-a9ad6cacb52b3ff4b337b4339f9bb1b4`、代次1，实际登录回调时间`2026-12-09T07:10:39.692+08:00`，TradingDay仍为`20261208`。23:16至23:19 UTC独立采样持续`broker_ready=true`、`settlement_confirmed=false`、`query_scheduler_busy`，报单/撤单/查询均false；恢复状态true、blocking0。不能从持续忙推断具体在途SDK请求或自动补做结算，也不将自然日替换柜台交易日。

### Relay已完成

先备份独立库`relay_ctp_feitai_r29_20261201_test`，暂停单独TEST API，复用既有`--reconcile-redis-restart`维护入口；固定端点、来源、epoch和两命令组均核对。115条已收reply/event共441246字节、42条已发布命令与Redis原entry/body/SHA一致，无未知发布被转换为可重发。核验和绑定更新在原PG事务完成，不写Redis、不创建组、不清PEL或重发旧命令。

仅原版本TEST后端与收件器恢复为PID2775491/2775490，reply cursor仍`1796718558322-0`、event仍`1796718558900-0`；启动按既有锁接管owner，115条原文和两条隔离记录保留。23:19 UTC公网接口`connection_error=null`、`capture.ready=true/state=running`，授权仍true；剩余不可执行是上述OC状态，未宣称报单恢复。两命令流尾及reply/event尾前后不变，新会话SDK报撤计数均0。

Redis命令组报告query lag39、trade lag45，但各组last-delivered均等于对应Stream尾、PEL均0；保留这一统计差异，不填写lag0，不据它重放旧命令。已收原文一致不证明所有从未收件记录均无缺口，也不替代OC本地责任审查。普通OC新session可自动识别；Redis实例重启的自动连续性核验/接续仍未实现，此次为显式维护。

生产API PID2330329及worker PID1568649不动，`/v1/status`实读production/ok、6配置/3启用/2可交易；涌盈388仍仅采集，未因日期变化自动开放。此前委托/持仓保留，本轮未处理或推定其终态。

证据及备份在`.runtime/feitai-test/recovery-20261208T2320Z/`；只读前后核验为`terminal-inspection-20261208T231624Z.json`及`terminal-inspection-20261208T231916Z.json`，均为私有运行材料，不入Git。没有新增产品代码或数据库迁移。

### OC最小下一步

只读检查本会话占用查询槽的实际请求、类型和开始时间，启动结算状态查询是否已完成、回包匹配结果及首个实际错误。Relay已收到新鲜完整心跳，无需用户再转交run_id/session；不要为排查重启、发新查询或重复确认结算。`query_scheduler_busy`持续数分钟不是根因结论；需用原有审计定位后再修，不能简单置ready或把本地授权替换为柜台已就绪。

## 12月7日新会话真实报撤与终端核验通过

21:32北京时间，用户通知新版OC已启动后，Relay通过生产站点的独立TEST入口完成一笔报单及对应撤单。下方20:08“等待新鲜心跳”的记录为此前时点，不再代表当前不可交易。没有重启任何服务、改授权、确认结算、补发旧命令或平仓，生产仍6配置/3启用/2允许交易，涌盈388交易关闭。

- 实读会话`ctpproc-fc7e61af00a64182ee8d83c087fa7438`、代次1、TradingDay`20261207`；登录、结算、三个命令入口和恢复状态就绪，TEST收件running/ready。旧路由、epoch和已核验run_id不变，Relay后端/收件器未为本次新会话重新配置或重启。本轮没有独立核对远端运行程序摘要，不把“新版已启动”当作版本指纹证明。
- 通过公网`/futures-test/v1/futures/orders/preview`预检无阻断，再由正常终端提交接口登记唯一新身份：`A2701.DCE / a2701`买开投机2手、限价5179。沿用已授权盘外人工TEST，价格参考12月7日15:00已归档收盘5189减10个tick（tick=1），不是当前实时报价；Meridian夜盘采集日20261208没有被混作OC的20261207。
- 命令12报单，Stream entry `1796650338116-0`，SDK请求4/同步0；21:32:18.680真实`working`，OrderRef=`000000010034`、OrderSysID=`641`、成交0/剩余2。仅在该笔真实working且撤单就绪时发送命令13，entry `1796650340528-0`，SDK请求5/同步0；21:32:20.697真实`cancelled`，累计成交0。两条accepted回执不代替撤成依据，没有新增成交或持仓。
- 新增两条reply及两条order事件共8251字节，均已持久收件并处理；全库33条原文245307字节与Redis entry/body及SHA逐条一致，原两条隔离记录保持。reply续读到`1796650340663-0`，event续读到`1796650340945-0`。两命令组pending=0；Redis仍报告历史entries-read/lag偏差（query lag35、trade lag24），不得把lag填写为0或据此重发历史命令，本轮两条发布及实际结果已分别核验。
- 公网终端当日Relay计数由0/0变为1/1，随后新心跳SDK本进程调用计数也变为1/1。桌面1440x1000及手机390x844的“委托/实时回报”均显示SysID641、5179、2手、已成交0、已撤单，连接成功、回报收件正常，无JS错误或页面横向溢出；浏览器检查只用GET/HEAD，不额外发单。首轮浏览器脚本仍停在默认持仓页导致等待委托行超时，修正为明确切到委托页后两视口通过，未改应用代码或重做报撤。

原始HTTP请求/回包、唯一幂等键、终态及浏览器证据在`.runtime/feitai-test/order-check-20261207/`；Redis/PG核验在`.runtime/feitai-test/terminal-inspection-20261207T133231Z.json`，均不入Git。原生InsertTime为21:30:40，早于本地采集约99秒，保留原值，不改写成Relay发送时间，也不据此计算网络延迟。

**结论与后续：** 当前有人值守TEST正常报撤、原位点收件、终端显示及报撤计数通过。可以继续使用[临时测试终端](http://relay-trader.quantstage.com/futures-test/)，不需要再次重启或手抄session。此次无成交，不抵扣成交分支、受控断连/重连、整日稳定性、CFFEX和生产验收；Redis实例重启的无人值守接续仍另列待办。OC本轮无需为正常报撤增加新协议或审批。

## 12月7日Redis接续与TEST后端已部署

20:08北京时间，Relay完成自身恢复，不等待用户手抄新的run_id/session。下节的“源码未部署”是前一轮历史状态。本轮不切生产、不更改OC协议或账户交易授权，也不启动/重启OC、查询柜台、报撤或确认结算。

### 本轮实际结果

- 固定TEST端点及epoch不变，独立PG的29条reply/event原文共237056字节、10条已发布查询/交易命令均与Redis原entry/body/SHA一致；另1条未发布登记不补发。迁移000065仅应用`relay_ctp_feitai_r29_20261201_test`，记录旧run_id `8a2a2b3e3da6a0a1715414b8f0e6f991cc154a28`到实测`84d6e0d7e2af3e3827367cab0f9d8476796a8bf7`的核验结果，不改旧命令的会话或运输目标。
- 新TEST收件器PID1680756、后端PID1681267已运行。收件仍从reply `1796219414119-0`、event `1796219414586-0`续读，维护操作本身不改owner/cursor，worker启动按原事务接管新owner。29条原文、2条隔离记录保留，未重新投影成新成交。
- 公网`/futures-test/v1/futures/terminal`实读`capture.ready=true/state=running`、持续授权及报撤授权true，`source_changed`已解除。当前`connection_state=stale`，最新OC心跳仍为12月4日06:17:41.846、4963d会话，不能据旧ready放行。
- 生产API PID1568735、worker PID1568649未重启，仍production/6配置/3启用/2可交易；涌盈388仅查询采集、不交易的配置保持。

### 复用的最小维护入口

`relay-ctp-worker --config /absolute/test-capture.json --reconcile-redis-restart`默认不运行其他动作；与`--run/--storage-check/--check-config`互斥。使用既有专用TEST数据库/Redis环境变量，不读取生产active-config。需先备份独立库并确保托管收件已停止及新命令发布已暂停。

检查固定来源指纹、账户、epoch和两命令组，持有原服务/receiver锁及发布表锁，逐条核对当前保留的全部收件与已发布命令。未知发布、原文缺失/改写、owner不符、活动收件或提交失败均拒绝，不部分更新。成功时在同一PG事务登记证据、更新运输绑定；stdout给出新配置和核验计数，须保存并与TEST后端清单一起生效。原始配置留档，不重复运行旧配置，不删除证据回滚。**该入口不写Redis、不清组/PEL、不补发命令，也不证明从未收到的消息不存在缺口或OC本地责任已闭合。** 已有组的lag/entries-read差异保留，不据此重放。

已登记的旧命令回包，只能沿同账户/来源/epoch/组的已持久核验run转换链处理，仍归原session/TradingDay，不变成新请求结果。无证据的来源变化继续拒绝。此为显式维护操作，尚未实现Redis实例重启的无人值守接续；普通OC每日启停已由上一轮跨会话接收实现并在本轮部署，不需要此维护步骤。

验证：`go test ./...`通过；隔离PG/Unix Redis的定向race回归21.078秒通过，覆盖8种接续场景、旧回包、跨会话及现有投影保护。测试用合成旧绑定和真实隔离Redis原文，不冒称物理断电/AOF重启验收。首次在线备份因连接参数传递失败中止，未改库；改为解析DSN后以独立环境字段调用pg_dump，备份成功才执行维护。私有备份、配置、核验摘要和失败空文件均保留在`.runtime/feitai-test/manual-terminal-20261202/`；部署后原文复核见`terminal-inspection-20261207T120840Z.json`，均不入Git。

**直接下一步：** OC已独立确认相同run_id/epoch及旧心跳，旧绑定可能导致`OC_SOURCE_CHANGED`，但尚未取得今日实际PID/加载配置/首条错误，不能确定根因。请只读取宿主机现有进程和启动日志，确认具体原因；不为取证重复登录/清状态/确认结算。Relay已在原位点等待，收到真实新鲜登录/执行心跳后沿常开策略重新计算能力，不再要求转交session或重新授权。没有当前心跳时继续显示不可报单，而不是伪造在线。

## 12月7日每日OC启停自动接续

用户明确每日由计划任务启动/停止OC，不能要求每天人工转交session、连接代次、TradingDay或run_id。本节取代历史说明中“每次换session都需人工对齐收件器”的操作要求；不是新的交易授权或OC协议。

**两种变化分开处理：** OC进程重启产生新session，从真实登录取得代次/TradingDay，沿用同一账户路由、epoch及持久状态；Redis的run_id不因OC重启变化。Relay自己读取Redis及现有心跳，不把用户抄送参数作为正常运行前置。Redis自身重启/替换是另一种连续性变化，不能用“每天OC都会重启”忽略它。

本轮Relay源码：

- 既有`relay-ctp-worker`托管模式同时启用`project_local_events=true`、`project_replies=true`时，收件健康绑定固定运输来源与`registered_commands.v1`投影能力，不再钉住一个进程session；配置中的旧session/代次/交易日仅作为初始上下文，不必每日改写。单会话审计CLI及只开一个投影器的模式仍不取得跨会话就绪能力。
- 查询/命令回执按已确认发布的原命令取session、代次和日期；委托、成交、拒撤事件按原发布记录登记日账范围，再执行既有严格原生身份/意图校验。不同日、同日重启及迟到旧回报可以续收，但不能把旧页拼进新请求、把拒撤当撤成或把重复成交再记一笔。
- owner/cursor及原文保留，进程重启继续使用服务已持久保存的位点；旧日期的真实冲突不会因进入新日期被隐藏。未登记/未知发布/错来源事件仍不入业务账本。
- 健康记录只证明两个收件投影器可工作，**不证明当前柜台登录或允许交易**。终端发送前继续取最新心跳，核对真实session/代次/TradingDay、时效、登录、结算及对应能力；收件重连、过期、背压、owner或运输来源变化照旧关闭发送，不自动重报、结算或查询。

**上线边界：** 本轮未部署、未切环境、未修改私有配置/在线PG、未重启OC，生产及TEST常开授权不变。启用需将独立TEST后端与托管收件器一起更新；旧后端不识别新的收件能力标记，会保守拒绝，不能只更新worker就宣称可交易。没有新增数据库迁移或wire字段。

验证：`go test ./...`通过；使用临时Unix socket Redis与一次性PG，两轮定向race回归分别51.666秒、17.063秒通过，覆盖托管收件、跨日/同日重启、迟到拒撤、重复成交、错会话/未知发布/来源变化、旧冲突持续阻断及现有断连/背压保护。外部业务Redis用例未启用，不计在线验收。首次隔离运行缺系统PG服务端路径，改用本机现有隔离工具链；首轮新查询测试夹具误把会话放在payload而非query_evidence，被严格解析拒绝，修正夹具后通过，未放宽协议。

**后续实际缺项：** Redis实例变化后的自动连续性核验与持久绑定接续尚未交付。应由Relay读取并核对来源、epoch/组、已留存原文和原位点，能够证明连续时再接续，无法证明才报警；不要求用户每天回传run_id，不清流/改组/重发未知命令。目前现场run_id变化且心跳仍停在12月4日，属于异常，不能以本轮跨会话源码修复冒称当前报单已恢复。

OC无需为本轮新增功能：按已约定cron在原目录/状态正常启停，现有心跳如实发布新会话和实际就绪即可；正常重启不需要再发材料包或人工开窗回签。账户结算/查询安排仍由Relay既有业务流程决定，本轮不实现自动结算或额外查询调度。

## 12月7日TEST终端不可报单现场核对

18:20及18:21北京时间只读复查，人工TEST授权仍为`authorization_persistent=true`、`submit_authorized=true/cancel_authorized=true`，未关闭或到期。实际不可发送是`connection_error=source_changed`及`execution.reason=relay_capture_unavailable`，不是新加审批或盘外价格限制。

- 当前TEST端点仍为`47.102.49.103:18186/DB0`，实测run_id为`84d6e0d7e2af3e3827367cab0f9d8476796a8bf7`；Relay配置及持久运输绑定仍为旧`8a2a2b3e3da6a0a1715414b8f0e6f991cc154a28`。epoch仍是`feitai-test-12a8e30174034e609f08a1781939557c`，两次核验期间来源稳定。
- 原收件器于12月4日06:17:46先报告Redis连接中断，06:17:47因`transport_binding/source_epoch_or_group_changed`停止，当前无该收件进程；不是12月7日下午生产账户权限调整造成。
- 完整SCAN `relay:test:v1:ctp_1022:*:hb`仅发现账户600102001，最后entry仍为`1796336261850-0`，原文时间12月4日06:17:41.846、session=`ctpproc-4963dca314672e940b50ce21d3e7e3bf`、代次1、TradingDay20261203。旧心跳可解码但已陈旧约84小时，不能用其中的true授予当前报单。
- 既有reply/event的29条PG原文、237056字节与Redis逐条相同，原owner/cursor及2条隔离记录保留。查询/交易组pending均0，但`entries-read/lag`与最后投递位点存在差异，不能当作全链路恢复完成或据此重发旧命令。未更改组、位点、绑定、权限或任何原文。

**当前最小交接：** OC只读确认今日实际PID/版本、Redis端点/DB/run_id、前缀、新session和最近启动日志，定位是否被旧run_id校验挡住或连接了其他部署；不要为了反馈重启、清状态、确认结算或发单。Relay在确认实际部署与新鲜心跳后核验并显式更新运输绑定，沿原reply/event位点恢复接收，旧命令和回包归属不改。无需新协议、再次用户交易授权或重复大材料包；现阶段没有足够证据将今日OC未发布归因于某个具体启动错误。

本轮仅只读诊断及文档更新，未恢复收件或宣称报单可用。证据位于`.runtime/feitai-test/terminal-inspection-20261207T102011Z.json`和`terminal-inspection-20261207T102134Z.json`，不入Git。生产仍6配置/3启用/2允许交易，涌盈交易关闭、其他生产账户及独立TEST常开许可不变，无柜台查询/报撤/结算或服务重启。

## 12月3日终端测评展示与独立收件状态

接续上一轮收件修复，终端将**柜台连接**与**Relay回报收件**并列显示。收件停止、恢复中、积压、绑定变化及过期均独立提示，不把柜台登录成功当作回报已可靠收到，也不把收件/API故障虚构为SDK断连。页面每秒复核已收到状态的有效期，即使下一次GET未返回也不能一直显示收件正常；这只更新显示，不发送命令或改变权限。

飞泰要求的七项前台能力已经覆盖：报单计数、撤单计数、两项超阈值提示，以及连接成功、断开连接、重连成功。Relay按柜台交易日统计唯一已发布命令，SDK次数单独标为本进程累计，二者不混算；默认提示阈值100/50，可在浏览器调整，超过阈值只提示、不拦单。真实断连原因和登录时间来自OC已有诊断字段，无需增加协议或重发材料。

本轮验证与部署：

- 69项前端单测、Go网页/API包及模板隔离检查通过。桌面1440x1000、手机390x844合成浏览器验证七项展示、阈值保存、收件异常与柜台状态独立、无新响应时状态过期和API失败不补零，业务API全拦截、写请求0。首次新增浏览器用例的时钟参数误用了毫秒数，改用明确datetime后通过；不是线上状态错误。
- 同两种视口使用真实GET显示当前4963d会话/代次1/TradingDay20261203、登录回调确认和回报收件正常。Relay当日计数0/0、SDK本进程0/0；没有把昨日6个本地委托或5笔成交算入今天，也没有据此认定空仓。
- 公网填写A2701.DCE、5127、2手的人工预检通过，报单按钮可用；价格仅用于表单检查，不是报价建议。浏览器没有点击报单/撤单，本轮柜台查询、报撤及结算动作均0。
- 仅更新网页服务，主API PID2985796；主环境仍production、三户交易权限不变，生产worker PID1103954、TEST后端PID2944659、收件器PID2978035及OC均未重启。常开授权未修改。同毫秒重连显示修正已随上一轮网页发布，不再是待部署项。
- 21:55:50只读复核：原来源/epoch/owner/cursor保持，29条PG/Redis原文共237056字节一致，命令登记仍11；21:57收件日志持续idle。只是本段连续运行，不代替整日稳定性认证。

截图与结果均在`outputs/recovery/`下：`futures-monitor-capture-20261203-r3/`（含已有OC十组离线显示样例复验）、`futures-monitor-capture-live-20261203/`、`futures-terminal-monitor-live-20261203/`，均不入Git。

**下一步只补真实场景，不再扩建OC功能：** 用户人工报单及对实际可撤委托撤单后，对照本日日计数、SDK增量和委托/成交/撤成；要展示超阈值可临时调低本浏览器阈值。当前断连记录为null，真实断连/重连仍未验收，需先核对活动单并约定受控窗口，不自动断网、重启、撤单或平仓。不因这轮显示通过升级CFFEX/生产验收。

## 12月3日TEST收件退出与终端不可用修复

用户反馈终端仍显示“期货报单不可用”。21:34实读确认：持续授权为true，OC仍为4963d会话/代次1/TradingDay20261203，登录、结算、报撤ready；Relay收件健康却为stopped，最后检查21:00:49，21:00:56双流以`capture_failed`退出。此前20:22也退出过，原日志均不足以证明具体网络/数据库原因，不将此次代码修复包装成已取得旧底层错误。

本轮只修Relay：

- 持续收件模式对**实际Redis只读调用**的超时、EOF/连接重置/拒绝连接等按100ms至5s上限退避，保留原服务、owner及PG位点，不重启进程。有限时长审计CLI仍按原规则报错退出。
- 重连中立即清除失败流的就绪时间，另一流继续运行也不能替它恢复ready；每次重试先复核run_id/epoch/组、原位点body/SHA和owner，成功收件与投影后才更新健康。提交后网络读失败按已提交位点继续，不重复投影。
- 只有读操作的网络错误可重试；数据库读写/提交失败、来源变化、缺失或改写历史、身份/投影冲突仍停止。没有提高命令重试次数，不补发查询/报撤、不创建组或清除记录。
- 进度日志新增脱敏`failure_stage/failure_reason`，不输出凭据/连接串；页面在已有风险提示区区分收件停止、恢复中、柜台未登录和参数未完整，而非只提示“权限关闭”。

部署前后29条PG原文共237056字节均与Redis/SHA一致，原有2条隔离记录不改，登记命令仍11。21:44:55独立收件器PID2978035开始续收，程序`relay-ctp-worker-reconnect-20261203`，日志`worker-reconnect-20261203.jsonl`；reply/event cursor仍为1796219414119-0及1796219414586-0，新owner按原事务接管。21:45接口显示capture running及DCE报撤enabled。独立TEST后端PID2944659不变；主API为部署网页更新至PID2978540，主环境仍production/三户交易权限不变，生产worker PID1103954和OC未重启。

验证：Go相关包、68项前端测试、隔离PG/Redis的race收件/健康/历史保护回归91.948秒通过；补充懒创建输出流重连等三项回归6.191秒通过。初次本机回归缺少隔离Redis环境及liblzf路径，补齐测试运行环境后重跑；不把被跳过/未启动的测试算通过。外部开发Redis专用用例未启用，未向业务Redis注入故障或合成消息。

公网1440x1000、390x844实际填写A2701.DCE/5127/2手，人工限价预检和“TEST 报单”按钮均可用，只有GET和无柜台副作用的preview，零报撤/结算。截图在`outputs/recovery/futures-terminal-reconnect-20261203/`，不入Git；该价格仅测试表单，并非建议报价。新收件器持续运行，不宣称整日稳定性已验收；后续异常从新的具体错误阶段定位，无需OC另加授权或重启。

## 12月3日飞泰人工TEST授权常开

用户明确要求测试终端报单权限保持开启。已将600102001的人工TEST策略改为`authorization_persistent=true`，移除原12月9日到期时间；报单和原有撤单开关均保持true，直到用户明确调整。范围仍是原DCE市场、每单最多10手及原开平能力，不新增生产权限或OC授权流程，不以设置遥远日期冒充无到期。

常开是Relay账户策略，不是无条件发送：新鲜心跳、当前会话/代次/TradingDay、收件健康、原生身份、合约/tick、数量及持仓/幂等规则照旧。单笔授权继续为有界短时证据，未知结果不重发；未显式选择persistent的旧策略仍按原日期到期，生产及其他账户不能借该配置获得常开权限。终端API新增可选`execution.authorization_persistent`供区分策略和当前可执行状态，OC wire不变。

仅重载本机19195独立TEST终端，当前程序为`.runtime/feitai-test/manual-terminal-20261202/relay-docs-persistent`，PID2944659，保留同一私有配置、manifest、PG及全部原责任；原manifest另存`manifest.before-persistent-20261203.json`。20:33:11东八区接口实读persistent/submit_authorized/cancel_authorized均true，DCE市场submit_enabled/cancel_enabled均true，capture为running。主站仍production，生产API PID2433487、worker PID1103954均未重启，OC保持4963d会话。

另发现原TEST接收器20:22:44因`capture_failed`退出，日志未给足以确定根因的底层原因，不能归因于权限到期。核对来源/epoch/会话和29条PG/Redis原文未变后，20:32沿原reply/event位点续接，现为`worker-persistent-20261203.pid/.jsonl`、PID2944366；不清位点、不补发订单、不用自动循环重启掩盖故障。这项可用性风险仍保留，授权常开不把失联伪装成可交易。

Go相关包及隔离PG/race定向回归通过，覆盖持续授权、到期旧策略、生产/错账户/混合配置拒绝、陈旧心跳/收件阻断、独立撤单和显式撤销、持久幂等及短时命令期限。首次新增撤单夹具未同步其刚创建的receiver owner，按既有seed方式补齐后通过，未放宽实际收件校验。本轮未发布柜台查询、结算、报单或撤单；私有配置及运行材料不入Git。

## 12月3日r31在线首验与终端续收通过

用户已部署r31。Relay核验`reference/oc_ctp_feitai_r31_online/`全部5项摘要，54条完整心跳的entry/body/字节数/SHA与当前Redis逐条一致；启动期未知代次/日期仍未知，52条登录及查询ready、44条全部入口ready，按原body复算最大就绪间隔4688ms，与材料相符。现有严格解析器无需放宽或修改协议。

实际路由仍为`test / ctp_1022 / 600102001 / 600102001`，新session为`ctpproc-4963dca314672e940b50ce21d3e7e3bf`，代次1、TradingDay20261203。真实登录成功观测时间为19:23:19.768东八区、SDK请求2；断连观测为null，本进程SDK报单/撤单调用均0。完整标准订单、持仓及资金范围未核验项仍为false，不因正常心跳升级。材料报告部署提交`3c519142beccc0c5ce9fc2186f55f4f8c808c1fa`及程序指纹，Relay没有远程读取运行中的可执行文件，也未独立审计结算SDK动作。

### 独立现场结果

| 项目 | 结果及范围 |
| --- | --- |
| 连续只读观察 | 19:46:42.622至19:51:48.207东八区，305.585秒、82条心跳，全部当前会话就绪；无解析错误、阻断或代次变化 |
| 实测时效 | body时间最大相邻间隔4931ms；298次约1秒采样，最新body最大年龄4870ms、达到5秒样本0。轮询采样不证明采样间隙从未陈旧，也不是硬实时保证 |
| 来源及业务流 | run_id/epoch不变；查询流49条、交易流25条，尾ID和两组pending/lag=0均前后不变；reply77/event41/DLQ尾位点不变，无新增命令 |
| 原文保全 | PG既有11条reply、18条event，共237056字节，逐条与Redis及持久摘要一致；各1条原隔离记录保持隔离，没有为清零标记成功 |
| 终端真实GET | 桌面1440x1000、手机390x844均展示“连接成功·登录回调确认”、原生时间、SDK本进程0/0及当日Relay发布0/0；无JS错误、业务写请求或生产API越界，无合成事实注入 |
| 现场不足 | 19:48:42一次终端GET暂时不可用，19:48:57恢复；未定位根因，不据后续成功宣称网络整日稳定。4931ms离5秒仍较近，继续记录实际时效，不延长期限 |

### Relay收件已对齐

此前`binding_changed`来自昨日停止的接收器，不是r31未登录。检查无活动接收实例、来源/epoch/PG服务及原文后，仅将私有capture配置的session/TradingDay对齐本轮，并启动现有`relay-ctp-worker`独立TEST程序。服务ID、数据库、来源和消费责任不换，重新接管时按既有事务规则轮换owner，**cursor及原文计数不变**：reply=`1796219414119-0`、event=`1796219414586-0`。19:50:50健康记录为running，终端`capture.ready=true`；不回放旧命令，不创建OC消费组、不清pending。

独立TEST接收器运行位置仍在`.runtime/feitai-test/manual-terminal-20261202/`，本轮为`worker-r31.pid/.jsonl`和`relay-ctp-worker-r31`；配置变更前保留`capture.before-r31.json`。持续服务保留运行，无自动重启脚本。主站仍production，生产API/worker、独立终端服务及权限配置未重启或修改；现有人工TEST许可仍受当前收件/心跳条件约束，没有借本次核验扩大权限。

原文及只读报告在`.runtime/feitai-test/r31-online-20261203T114641Z/`，浏览器证据在`outputs/recovery/futures-monitor-r31-live-20261203-r2/`，均不入Git。本轮新增可复跑私有材料回归及真实GET监控页面检查；首次测试脚本的摘要数字类型、折叠连接记录读取方式已修正，不是OC解析或页面故障。

```bash
RELAY_OC_ONLINE_HEARTBEAT_DIR="$PWD/reference/oc_ctp_feitai_r31_online" \
  go test ./internal/futures -run TestOCPrivateOnlineHeartbeatReview -count=1 -v
.venv/bin/python tests/integration/futures_monitor_live_smoke.py \
  --base-url http://127.0.0.1:9092 \
  --session ctpproc-4963dca314672e940b50ce21d3e7e3bf --trade-date 20261203 \
  --output outputs/recovery/futures-monitor-r31-live-new
```

### 下一步无需重复材料

1. **可以进入已有人工TEST报撤验证**：分别对照Relay唯一发布计数、OC进程SDK计数和真实订单/成交/撤成；两种计数不相加，不把历史journal attempts当SDK调用。当前本进程为0，尚无在线增量验证。本轮不代用户发单、补单或平仓。
2. **连接场景独立安排**：真实断连/重连尚未发生，null不能当“断连已测试”。先核对当前活动单，再在明确受控窗口验证断连原因/时间、成功登录及代次、重连不清SDK计数。无需为当前正常会话再次重启或确认结算。
3. **网页同毫秒重连修正已发布**：首验时未部署，随后已随21:45网页更新发布，并在本页顶部接续验证；不再增加OC协议或计数平台。

这关闭“新版完整心跳到达、当前会话续收、前台真实诊断显示”的首验，不等于真实报撤计数增量、断连恢复、整日稳定性、CFFEX或生产验收通过。以下旧现场状态按时间保留。

## 12月3日完整心跳与调度补交通过

`reference/oc_ctp_heartbeat_followup_20261203/`的13项摘要全部通过。旧固定实现`da599a4`的完整主循环样例已补齐；调度修正固定为`d7b9ea271a66c27cf556a2f72f9c209144020c16`。材料明确仅本地验证、未部署。**此前要求补一条完整心跳的事项已关闭，Relay不需要修改解析器、wire或5秒时效，也不再索取同类材料。**

### Relay独立核验

- 3054字节旧固定body摘要为`a37c5c0f282b5694a763c5aed6a4a66a84331129351831073fc6c49515ca2e96`，与出处内SQLite主循环对象内容一致；JSON/SQLite两种完整运行样例均严格解码通过。不是在最小夹具上补字段后放行。
- 新调度9条编码器原body逐一核对字节数/SHA及完整解码；`scheduled-normal.body.json`与其中一条原字节相同。25项准入证据、新增连接观测和进程SDK计数可由现有诊断出口展示，原文保持，检查结果不产生交易授权。
- 正常能力与业务证明分开：OC可接命令不代表全量订单/持仓或资金范围已核验；样例中的false继续为false。未给Relay交易许可时仍拒绝；错session/代次/TradingDay拒绝；默认心跳时效4999毫秒内可用于查询证据，5000毫秒即拒绝，没有因调度变更延长期限。
- 固定旧样例沿用合成业务时钟2026-11-17，连接观测取实际离线采集时间12月3日；保留这种测试时钟差异，仅用于结构/值核对，不能用于真实连接先后、运输时延或当前会话准入。不向任何账户Stream投递样例。

| 合成owner工作耗时 | 按9条body时间独立复算的组内最大间隔 | OC报告下次发布时旧body最大年龄 |
| --- | --- | --- |
| 0ms | 4501ms | 4652ms |
| 200ms | 4352ms | 4504ms |
| 1800ms | 3799ms | 3950ms |

各组均含150ms模拟发布延迟、0业务命令。第一组与OC报告的4500ms相差1ms，可能来自计时/取整口径差异，保留双方原值；不宣称已独立复现其内部计时。第三列为OC测试报告，没有接收端到达时间可供Relay独立复算。旧版慢循环日志的5470ms和首次修正失败记录保留，不写成首次全绿。新调度逐循环检查、预留500至2500ms并在休眠时让出发布机会，方向正确；不可中断IO、网络延迟或进程停顿仍可能陈旧，不构成硬实时保证。

Relay的可复跑离线测试覆盖上述原文、诊断出口、时效及身份反例，相关Go包、定向race与8项前台统计/连接回归通过。OC交付16项定向CTest（311.30秒）作为交付方结果记录，不冒称Relay重跑OC或全部测试。私有材料不入Git。

```bash
RELAY_OC_HEARTBEAT_FOLLOWUP_DIR="$PWD/reference/oc_ctp_heartbeat_followup_20261203" \
  go test ./internal/futures -run TestOCPrivateHeartbeatFollowup -count=1 -v
```

### 下一窗口直接执行

1. OC按已有原目录发布方式固定新包，保留账户、路由、epoch、state及未决订单；发布部署由用户安排，本交付不是自动重启或结算授权。不再增加协议/审批/指标账本。
2. 新版启动后，Relay先核对实际版本、新鲜session/代次/TradingDay及两个诊断块，再对齐独立TEST收件器，沿原持久位点续收；生产主服务保持production。上轮同毫秒重连的网页修正也在这一窗口发布，本轮仍未部署。
3. 首轮只读观察至少5分钟，记录实际`produced_at`间隔、Relay收到时的年龄、解析错误和收件状态，不将一次小于5秒等同整日稳定。通过后由用户人工验证现有报撤及SDK次数；真实断连/重连另约受控窗口，先核对活动单，不为测试自动撤单/平仓或重复结算。

本轮19:07东八区只读接口仍见旧进程会话的代次3、TradingDay20261203、登录ready，新增两个诊断块未提供；独立TEST收件为`binding_changed`，交易保持关闭。这不是新调度已上线，也不是要求OC再次重启的理由；对齐收件是Relay下一窗口的工作。未切环境、调整权限、启停服务或发送柜台查询/结算/报撤。以下12月2日“缺完整心跳”结论仅作历史保留。

## 12月2日终端观测实现交付复核

已核验`reference/oc_ctp_terminal_observability_impl_20261202/`的16项摘要及10条独立body与汇总内UTF-8原文。固定实现为`da599a4673d6d8df086b7d3e7d2670b9ce147235`，材料声明仅离线、未部署；14项OC定向CTest日志是交付方结果，Relay没有重新执行OC SDK测试。

**新增两个诊断块可以沿现有协议接收，无需再改字段或新增确认机制。完整正常运行心跳兼容性仍缺一条样本，不把最小编码器夹具当成在线就绪。**

| 核对项 | Relay独立结果 |
| --- | --- |
| 10组连接观测和SDK计数 | 全部解析通过；null、有符号断连原因、未知代次及9007199254740991保持准确，不转成0或日统计 |
| 完整body严格解码 | unknown/blocked两条关闭态通过；其余8条按材料声明省略既有准入字段，完整解码拒绝，不放宽保护来凑通过 |
| 完整运行结构兼容 | 将各组新增块叠加到现有正常/阻断完整测试心跳，共20组通过，权限不变；这是明确的合成组合，不是OC完整主循环采样 |
| 终端显示 | 桌面1440x1000、手机390x844各10场景通过；原生成功、断连、重连、重试失败、阻断、新进程及未知计数分开，重复心跳不重复追加记录 |
| Relay修正 | 毫秒精度下断连与更高代次成功登录同刻，正确显示重连；同代次同刻的连接记录先登录后断连。缺代次或逆序时间不据此证明重连 |

当前SDK计数仍仅为本进程累计，不与跨会话的Relay发布日统计混算；实际调用后的同步拒绝可增加SDK次数，本地拒绝/重复消息不能增加。最近两个连接观测槽不是全量连接日志，未观测到的尾部不补造。

### 接下来的联合执行

1. **OC只补一条完整心跳**：用此固定版本现有主循环离线测试输出正常body，保留全部既有`admission_evidence`，包括`trade_preparation_pending/trade_response_pending`等。无需重做本批样例、登录、报单或重打材料包；当前8条拒绝是夹具完整性限制，不据此认定真实主循环已坏。
2. **保留既有心跳时效规则并对齐发布调度**：材料仍声明5秒调度，已有约5.2秒现场间隔与Relay5秒报单时效不匹配。OC在既有循环让出调度/适当提前发布，Relay不静默放宽或用自动重发掩盖；不增加业务门禁或协议。
3. **确认部署窗口后做只读首验**：固定程序部署并核对新session/代次/TradingDay；Relay按实际绑定对齐独立收件器，沿原owner/cursor续收，不借旧ready开放交易。核对真实新增块后再做已约定的人工测试；本轮不授权重启或断网演练。
4. **真实场景验收**：终端对照真实SDK调用前后累计及关联回执；断连/重连需在另行安排的受控窗口显示原原因、时间及匹配登录成功，不以本轮截图代替。先核对既有未完成订单，不能为凑展示自动撤单、补单或平仓。

只读现场观察：接口返回时间12月3日07:31:12东八区，新会话登录就绪但两个新增块均未提供，TEST收件状态为`binding_changed`、交易关闭。前一次GET曾返回`redis_unavailable`，后一读恢复，不能据此称网络稳定。这是Relay下一窗口需处理的收件绑定，不要求OC为此重启。主站仍production，本轮无服务启停、环境/权限调整、柜台查询、结算或报撤。

Relay代码及回归已完成，**本轮同毫秒展示修正尚未部署**。67项期货JS、Go相关包/全量回归及定向race通过；浏览器使用本地脚本覆盖，全部业务API拦截，写请求0。首次浏览器新增夹具的时钟安装顺序有误，修正测试时钟后通过；不把夹具失败当现场断连。证据在`outputs/recovery/futures-monitor-oc-impl-review-20261203-r4/`，原交付与运行材料不入Git。

```bash
RELAY_OC_TERMINAL_OBSERVABILITY_DIR="$PWD/reference/oc_ctp_terminal_observability_impl_20261202" \
  go test ./internal/futures -run TestOCPrivateHeartbeatObservability -count=1 -v
.venv/bin/python tests/integration/futures_monitor_smoke.py \
  --base-url http://127.0.0.1:9092 --local-assets \
  --oc-review-directory reference/oc_ctp_terminal_observability_impl_20261202 \
  --output outputs/recovery/futures-monitor-oc-new-check
```

## 12月2日飞泰终端七项展示与OC最小增量

用户要求测评信息必须直接出现在终端/控制台，不能只写日志，并确认券商没有指定计数阈值。Relay已增加常驻统计/告警/连接区，保持生产站点的独立`/futures-test/`入口，不切主环境。OC本轮材料`reference/oc_ctp_terminal_observability_20261202/`的3项摘要核对通过，材料明确仅候选，当前r30尚未输出新增块。

| 测评项 | Relay实现及准确口径 | 现场剩余项 |
| --- | --- | --- |
| 报单笔数 | 当前固定账户路由、实际柜台TradingDay的`published/order.submit`唯一命令数；跨session累计，不受前台分页/刷新/重投影响 | 已可显示；不是SDK或交易所受理次数 |
| 撤单笔数 | 同口径`published/order.cancel`数；撤单发送与撤成分别保留 | 已可显示；不能按cancelled订单数代替 |
| 报单超阈值提示 | 默认100笔，本浏览器/完整路由下可修改；严格大于时红色前台提示 | 阈值不是券商限制，不自动拦单 |
| 撤单超阈值提示 | 默认50笔，与报单独立设置/告警 | 同上 |
| 连接成功 | 新鲜心跳broker_ready确认当前登录就绪；原生成功回调提供后展示其真实时间 | 原生时间待OC增量 |
| 断开连接 | 仅由`last_front_disconnected`展示原nReason及回调时间；broker_ready=false单独表示未就绪 | OC实现并发布真实断连观测 |
| 重连成功 | 同进程、断连后更高代次的匹配成功登录回调；当前状态仍需新鲜broker_ready。旧版本仅可显示心跳观察到的代次增长/登录恢复 | 原生成功记录待OC；新进程不冒充旧进程重连 |

### 接收口径已经就绪

接受OC现有候选的两个可选`adapter_context`块，不要求新协议、动作、流或下游确认：

- `connection_observation.last_front_disconnected`：可空；非空时原整数`reason_code`、带时区的`observed_at`、可空`connection_generation`。原因不是ErrorID，也不由数值推定柜台内部故障。
- `connection_observation.last_login_success`：可空；非空时匹配成功登录回调的`observed_at`、正整数`connection_generation/sdk_request_id`及原生`trade_date`。两个观测归属外层进程session，不能用心跳发布时间或同步返回0替代。
- `sdk_call_counts.scope=counter_session`，`req_order_insert_total/req_order_action_total`分别可空或非负整数，包含实际进入SDK后的同步拒绝/执行未知，不包含本地校验失败、重复投递、查询或回调。终端单独标注“SDK本进程调用”，不与当日Relay发布数相加，不把旧`submit_attempts/cancel_attempts`当调用数。
- 正常和阻断心跳均支持；块缺失或值null仍未知，不填零。新增诊断不改变既有交易/查询权限、来源/会话核验或OC交付终点。计数按JSON精确整数接收，超出JavaScript安全整数范围拒绝，断连原因按原生有符号32位整数保留。

连接区显示当前状态并提供最近32条本页记录，原生回调时间与页面观测时间明确区分；相同观测/重复心跳不重复追加，迟到旧代次不回退当前连接。页面重开仅能重新展示OC的最近观测槽，不声称完整历史日志。心跳超过30秒、Redis/HTTP失败显示状态未知，不伪造SDK断连；这仅是展示时效，不放宽既有交易门禁。两个最近观测槽可能遗漏心跳间发生的多次连接变化，不能宣称全量连接审计。

统计读取独立PG，不写命令/状态、不调用柜台；仅已确认XADD发布计数，attempted另显示“发送结果未知”，未发出/仅登记不计入。当前心跳没有TradingDay时只显示数据库最近已知交易日，不按自然日期造柜台日期；账库不可用显示`--`而非0。SDK本进程累计不因每条心跳而累加，也未实现跨进程SDK总账；缺最终心跳的尾部不推为0。测评当前使用明确的Relay已发口径，若券商要求SDK口径日汇总，需按实际会话覆盖另做核对。

### OC直接下一步

按本次两个块实施，保留原名字/null/语义，固定提交后提供真实编码器产生的正常、断连、重连、未知及阻断完整心跳，附调用边界离线回归。验证重复命令不增调用数、同步非0增加、重连不清零、新进程重新计数；无需新增持久指标库或交易授权。Relay已并行完成解析及UI，不等下一次原则回签。**本轮不要求现场断网、重启、结算或发单；部署新版及真实连接场景验证另约，保留当前未完成订单。**

本轮Go全量、70项JS、隔离PG/race通过；105条命令样例覆盖跨会话/日、超出分页、重复/未发送/未知及隔离，正常/阻断心跳候选字段与null回归通过。桌面1440x1000/手机390x844合成浏览器覆盖计数、阈值保存、双超限、原始断连、重连、陈旧/读取失败，全部业务API拦截、写请求0。首次浏览器回归发现临时页面静态资源白名单遗漏新脚本，已补并增加Go回归。合成测试不是OC增量已上线或飞泰现场验收。

22:17东八区仅更新网页/API及独立TEST19195后端；主站仍production/三户权限不变，生产worker PID1103954及TEST收件器PID2401047未重启，OC不动，无新增柜台命令。当前真实统计为20261202报单6笔、撤单1笔、发布未知0；新SDK/原生连接块仍未提供。私有运行日志位于`.runtime/feitai-test/manual-terminal-20261202/backend-monitor.log`，浏览器证据位于`outputs/recovery/futures-monitor-20261202-public/`及`futures-monitor-live-20261202-verified/`，不入Git。公网桌面/手机真实GET计数与API一致，写请求0；22:22收尾命令流仍25条、原run_id/epoch/session未变，两环境配置及TEST manifest摘要与更新前一致。

## 12月2日人工四笔成交与入账匹配修正

用户四笔人工订单均为a2701/DCE买开1手，价格依次5133、5131、5120、5100，真实订单回报均filled、累计1、剩余0。4条原命令与16条输出（4回执、8订单事件、4成交事件）逐一比对Redis物理entry/body及PG字节/摘要一致，4个唯一成交关联至各自原单、合计4手、冲突0。飞泰用户提供的测试规则是1手全成，不据此推定正常实盘撮合或降价一定可撤。

额外发现并修复Relay内部投影问题：收件器查询心跳时效为15秒，网页交易发布目标该可选字段为0；原代码整体比较`TestQueryTarget`，把策略差异误报为`foreign_publication_target`，原文虽已收件，业务投影仍待处理。现在仅在回执/本地事件入站比较中忽略这一查询策略字段；双方target仍须合法，来源、run_id、epoch、组、session、代次和交易日均保持严格一致。原发布目标和报文不重写，交易发送前的精确核验及5秒心跳门限不放宽。

北京时间21:52仅更新独立TEST收件器，以原service_id、来源和PG owner/cursor续接。首次处理17条本地事件及7条交易回执，均成功、无冲突/待关联；包含用户随后两笔订单及一次撤单，不把它们混入上述四笔。21:56终端API实读为6委托/5个成交事实：原4笔全成，另2手单cancelled/成交0、5手单working/成交2/余3。原文中已撤单的leaves_qty=2保留为未成交撤销量，不擅自归零；余单及持仓由用户处理，本轮没有代发查询、报撤、结算、补单或平仓。

收到的成交原始日期为2025-12-30，而会话TradingDay为20261202；字段保持原样，手续费未知仍null。此处仅证明TEST原始报单及回报关联通过，不据异常源时间计算运输延迟或宣称生产清算日期验收。21:56一次终端GET报告`redis_unavailable`，随后独立来源/epoch读取及页面GET恢复，收件器仍正常；不隐去瞬时不可用，也不将短窗口通过当整日稳定性。

验证：`go test ./...`及隔离PG/race的入站会话比较、成交先到、拒撤、交易回执和查询重开防重通过；新增反例覆盖错来源/run_id/epoch/组/会话/交易日/代次及非法查询时效。原4条命令/16条输出的只读原文核对结果保存在`.runtime/feitai-test/manual-terminal-20261202/four-fills-verified.json`，接收日志同目录，不入Git。生产API/worker、TEST网页服务及OC未重启，主环境/权限保持原样。OC无需修改协议或重新发布这批已确认输出。

## 12月2日人工订单状态与实时回报修复

用户反馈人工下单后终端没有同步委托/成交。核对结果分两层，不据此认定OC丢回报：

- 21:23:09东八区的a2701/DCE卖开1手、5127，独立TEST库命令4只有登记，没有publication尝试或entry；完整保留的18条`cmd.trade`中无该message_id，两组及OC命令计数亦无新交易。先停止唯一TEST发送后端，再锁定原登记核对来源/epoch及保留流，追加`not_published / operator_verified_no_publish_attempt`，释放本地待发送责任。原命令/body保留，不产生柜台拒单/撤成/成交，不补发。
- 相邻心跳为21:23:04.464和21:23:09.662，HTTP响应结束21:23:09.547；发送前复核跨过5秒有效期是现有证据支持的解释，但旧代码未记录具体拒绝分支，不能声称已有该分支日志。新代码仅在尚未提交发送尝试、明确返回门禁失败时保存`prepublication_gate_closed`及`append_invoked=false`，既有attempted/unknown不改为未发出，注册后崩溃也不自动收口。原幂等键只能读原结果，不自动重试。
- 页面过去默认查询事实且无实时成交字段，确实会隐藏新委托和成交。现在API在原登记/发布来源、会话及原意图校验后提供`local_orders/local_fills`；使用既有投影规则去重，同成交ID冲突明确报错，先到成交可独立观察，迟到working不覆盖filled/cancelled。手续费未知保持null，不把事实查询的观测ID当经济成交。
- 委托/成交默认“实时回报”，历史查询事实仍可独立切换；沿既有每秒终端轮询更新，不冒称新增了SSE。浏览器对未决原请求自动GET核对，单请求最多约每3秒一次；不自动POST、撤单或补单。已知未发出与柜台拒绝/已受理/成交分别显示。

运行：只更新主站网页/API与独立TEST19195后端，生产仍production、三户权限不变，worker PID1103954未重启。约21:39:47 TEST收件因Redis连接超时保护停止，后端亦记录TCP timeout；21:41重新只读确认原run_id/epoch和命令流，再以原service_id及PG owner/cursor显式续接，未重建组或清理pending。reply位点仍`1796121089668-0`、event仍`1796038691063-0`；这是短暂恢复，不证明整日稳定性或网络根因。OC未重启、结算未操作，命令流仍49query/18trade，本轮没有向柜台发送新命令。

验证：Go全量、隔离PG/race的发送前失败/重复请求/未知发布/实时委托成交通过；59项期货JS通过。桌面1440x1000及手机390x844浏览器合成回报验证自动working到filled、实时成交、历史事实分开、未发出自动GET更新；全部API拦截，业务写请求0。这不是新真实报撤验收，用户下次人工测试才产生现场回包。私有核对及接收日志保留在`.runtime/feitai-test/manual-terminal-20261202/`，浏览器证据`outputs/recovery/futures-live-events-20261202-verified/`；不入Git。

OC无需为本轮修改协议、重发旧消息或补查询。当前约5.2秒心跳间隔与Relay既有5秒准入仍可能出现短暂关闭，需单独明确对齐，不能靠自动重发掩盖。未知资金/历史事实隔离、生产准入和CFFEX验收边界不变。

## 12月2日飞泰TEST人工限价与报撤开放

用户本轮明确要求开放临时终端，并确认“飞泰TEST允许盘外人工限价”。现有 `/futures-test/` 改为可人工报撤，**生产仍为production，不切换证券账户或重启生产worker，不启动/重启OC、不确认结算、不代用户下单。** 下节只读说明保留为历史。

- 主站新增显式 `service.futures_test_trading_enabled=true`，仅开放临时前缀下既有orders/cancels/preview三个POST及原请求GET核对。POST先验证同源JSON，再探测固定本机后端的TEST execution标识，确认后才转发；只读/生产/无标识后端不收到写请求。生产Cookie/Authorization不转发，不代理证券写接口，不回退生产。
- 独立服务沿19195及 `relay_ctp_feitai_r29_20261201_test`，显式启用期货执行及可写TEST连接；启动核对实际数据库名称和读写模式，不构造证券账本/发布器/定时任务。原只读入口仍拒绝带交易策略的观察清单。
- 仅 `test / ctp_1022 / 600102001 / 600102001` 可配置 `execution.markets[].manual_test=true`；DCE、投机、买卖开仓，最多10手；合并平仓继续要求当前可信持仓/冻结占用，缺快照不当空仓或自动放行。当前授权截止2026-12-09 23:59:59+08:00，可提前关闭。该配置不是OC业务授权，也不改变普通市场的时段/行情规则。
- 人工定价的本地证据 `manual_test_limit.v1` 保存Meridian真实合约目录、原生映射及tick；不获取报价快照、不伪造盘口/涨跌停，不用实盘报价限制仿真柜台。价格/数量按用户输入原样登记；交易日来自当前OC会话，不取行情或日历日期。短时命令有效性、来源/epoch、当前会话、幂等与未知不重发继续保留。OC wire不变，不需OC新增功能。
- 接收器曾于20:41保护停止，21:05以原service_id/source/run_id/epoch/owner/cursor显式续接，并开启本地订单/成交及reply投影，未改验收起点或重建组。此次健康就绪额外绑定投影目标session/代次/TradingDay，旧健康不能授权新会话；服务持久运输绑定仍独立于session，换会话只需明确对齐投影后沿原位点接收。旧格式健康只关闭执行，不清除历史。当前为4a6a31会话/代次1/TradingDay20261202。
- 页面每秒刷新当前TEST状态及本地委托，显示人工限价与报撤权限；持久历史事实仍标注非业务快照/未核验，未知资金不进风险计算，查询观测不生成可撤委托。取消仅对应真实已受理/working且有余量的本地订单，失败/未知不自动再撤。

验证：Go全量、独立PG人工报价/幂等/平仓保护及收件会话隔离、定向race、57项期货JS通过。公网桌面1440x1000及手机390x844实际填写人工价格并预检，按钮可用、无页面异常/横向溢出；所有柜台写请求由测试脚本阻止，只有无副作用preview POST。本轮PG仍3查询/0交易发布，Redis49query/18trade未增加。独立服务/配置/心跳和备份在 `.runtime/feitai-test/manual-terminal-20261202/`，浏览器证据在 `outputs/recovery/futures-manual-20261202/`，不入Git。

```bash
python tests/integration/futures_manual_terminal_smoke.py \
  --base-url http://relay-trader.quantstage.com --account 600102001 \
  --security C2703.DCE --price 1.000 --qty 2 \
  --output outputs/recovery/futures-manual-new-check
```

示例价格只验证编码/tick，未向柜台发送，不是推荐交易价格。实际成交/撤成、跨会话恢复及整日稳定性仍需现场验证；既有5秒心跳门限不因为页面轮询延长。若收件停止或心跳陈旧，权限自动关闭，不能强制ready；不得把本轮页面上线写成生产期货验收通过。全部测试后仍归并正式 `/trade` 并撤掉临时挂载。

## 12月2日生产站点临时期货入口

用户要求保持生产环境，同时访问独立期货TEST终端，并明确这只是临时页面。**现已在生产 `/trade` 增加“期货 TEST · 只读”，入口 `http://relay-trader.quantstage.com/futures-test/`；未切换主环境或生产账户权限。** 下节“只在本机/生产API未更新”是本轮之前的状态。

- 可选配置 `service.futures_test_viewer_url: http://127.0.0.1:19195` 挂载既有只读服务。配置仅允许显式端口的本机HTTP地址，拒绝远端、凭据、路径及同服务端口。主站不直接接TEST数据库/Redis，生产期货配置限制不放宽。
- 共享既有终端模板/静态文件；TEST页面所有API/SSE在 `/futures-test/v1/` 下。只代理状态、期货账户/命令历史及Meridian期货目录/快照/K线的GET/HEAD，写请求405，其他路径404。转发不带生产Cookie/Authorization，后端必须给出独立TEST只读标识；错环境、重定向或断开返回502，不回退生产数据。
- 页面持续标注TEST只读，可返回证券生产；不展示证券账户空列表或证券库依赖状态。仍显示12月1日30订单/18成交/1资金及今日心跳，历史/未知语义不变；只读刷新读取Redis/PG/Meridian，不触发柜台查询，不构造报撤发布器。
- 20:13后只更新9092网页/API进程，PID2289994；生产worker仍PID1103954，自11月24日起未重启。更新前后均production、三户enabled/trading，数据库/Redis/worker健康。私有配置经结构化比较确认只新增挂载URL，原配置/二进制备份在 `.runtime/feitai-test/viewer-mount-release-20261202/`，不入Git。
- 独立19195观察服务PID2270138，PG连接仍只读。原TEST接收器20:00:57以 `capture_failed` 保护停止，现有日志不足以确认根因；20:12核对来源、持久owner/cursor及相应原文后，以同配置显式续接，PID2288115，未改来源/epoch或初始验收起点。reply cursor仍 `1796121089668-0`，event仍 `1796038691063-0`，收尾health为running。新owner由既有接管事务生成，分别为 `4cc8bd84bcd6f2e5e49cf2f8469d235e5430b5ff857bcb5736d3190e5e107725`、`9cab83ca85c517ccb895e92252858bf6329c9961610470bbbb1d84d52f43424f`。没有自动重启器；保护停止如实保留，不能宣称整日稳定性通过。

验证：`go test ./...`、docs/config/API race、72项JS、隔离事实/命令历史回归通过；生产29项GET页面/API检查通过。真实GET事实表桌面1600x1000/手机390x844与接口逐行一致，公网 `/trade -> /futures-test/ -> /trade` 往返通过，写请求/跨环境API请求均0，无页面错误/横向溢出。回归初跑修正了测试脚本对可空heartbeat的取值和模板侧栏断言；保留真实不可用状态，不填造心跳。证据在 `outputs/recovery/futures-mounted-live-20261202/`、`futures-portal-public-20261202/`，不入Git。

```bash
python tests/integration/futures_live_readonly_smoke.py \
  --base-url http://127.0.0.1:9092 --mount-path /futures-test \
  --account 600102001 --output outputs/recovery/futures-mounted-check
python tests/integration/futures_portal_smoke.py \
  --base-url http://relay-trader.quantstage.com --account 600102001 \
  --output outputs/recovery/futures-portal-check
```

**撤除安排：** 完成全部约定测试和正式期货账户接线后，期货功能进入正式 `/trade`，删除临时挂载配置及入口/代理，复用已有UI组件。不将测试库/测试账户改名当生产，不把这次页面部署当生产期货交易准入。现在可关闭配置项并正常更新网页服务以撤掉入口，无需切换生产环境或清理TEST状态。

本轮不启停OC、不新增登录/结算/查询/报撤，不增加OC协议或下游确认。独立TEST仍只有原3条查询登记；下一项继续业务关联和固定版本稳定性，不重复三查询转换。

## 12月2日独立TEST终端与持续收件已运行

本节取代下节“独立终端/持续收件待接线”。**生产主服务仍为9092，未切环境、重启或部署；独立本机TEST页面为 `http://127.0.0.1:19195/trade`。** 这不是公网生产页面升级，也不是新增柜台查询/报撤窗口。

### 实际状态

- 19:37至19:44北京时间只读核验新session=`ctpproc-4a6a31d35deffdaa4dda9a06689954a6`、代次1、TradingDay=`20261202`；登录/查询及transport recovery就绪、blocking=0。run_id=`8a2a2b3e3da6a0a1715414b8f0e6f991cc154a28`和既有epoch未变。结算/报撤ready来自OC心跳，不表示Relay独立核验了新PID/exe或结算SDK行为。
- 终端接独立库 `relay_ctp_feitai_r29_20261201_test`，只读PG连接开启 `default_transaction_read_only=on`；不接证券主库，不构造证券账本/发布器/定时任务或期货执行服务。独立模式遇到 `execution_enabled=true` 或清单带执行策略时拒绝创建观察依赖，不因OC接受交易而开放本机报撤。
- 真实页面显示12月1日三批事实：30订单（26已映射/4待核验）、18成交（5/13）、1资金（0/1）。今天的新心跳与昨天查询明确分开，显示“历史会话采样”；今天持仓尚未查询不解释为空仓。全部事实仍不入正式账本/风险计算，原生字段和值保持。
- 19:44以现有 `cmd/relay-ctp-worker` 恢复reply/event持续收件。保持原service_id、来源、库及配置，从PG保存的owner/cursor接管，未重新初始化。接管后reply cursor仍 `1796121089668-0`，event cursor仍 `1796038691063-0`；原位点对应body在Redis仍存在，health为running，没有新增输出可读，不冒称完成新业务回包验收。
- 原3条命令/3个结果及两个验收起点留档保持；命令流49条query/18条trade是历史累计，两个OC组pending/lag=0。本轮未发布查询/结算/报撤、重启OC、改消费组、清pending或补旧DLQ。心跳为页面实时读取，不声称本轮启动了hb/DLQ全量长期归档。

### 运行与复现

私有目录 `.runtime/feitai-test/r29-viewer-20261202/` 保存viewer配置、无执行策略的manifest、二进制、PID及日志；凭据只在受限配置/进程环境，不放命令参数或Git。启动时viewer PID2238333、receiver PID2238263仅供本次记录，后续必须核对实际PID及可执行文件，不能盲目据旧PID停止进程。

接收器继续使用 `.runtime/feitai-test/r29-session-20261201/capture.json` 和独立环境变量 `RELAY_CTP_CAPTURE_REDIS_URL / RELAY_CTP_CAPTURE_DATABASE_URL`，从已有服务持久记录续接，不把原初始检查点重置为当前游标。它保留12月1日发布目标用于原查询投影；**将来发新会话命令前，应显式更新投影目标并沿原服务位点重载，不能修改旧命令/回包归属或复用旧session发查询。** 本轮没有为展示发送新查询。

使用现有程序，不新建运行框架：

```bash
go build -o .runtime/relay-ctp-worker ./cmd/relay-ctp-worker
.runtime/relay-ctp-worker --config /absolute/private/capture.json --check-config
# 只有准备好专用TEST环境变量和原服务位点后，才执行 --run。
go build -o .runtime/relay-futures-viewer ./cmd/relay-docs
.runtime/relay-futures-viewer -config /absolute/private/viewer.yaml -addr 127.0.0.1:19195
python tests/integration/futures_live_readonly_smoke.py \
  --base-url http://127.0.0.1:19195 --account 600102001 \
  --output outputs/recovery/futures-live-readonly-20261202
```

测试只允许本机URL，使用真实GET响应，不注入合成事实；拦截所有非GET，验证桌面1600x1000/手机390x844六组表格、待核验筛选、历史标记、原生详情与API逐项一致、按钮禁用及无页面溢出。截图/结果保存在上述私有outputs目录。测试初跑的本机代理502和Playwright参数引用错误已修正，不是柜台故障。全量Go、启动/API/worker定向race、72项JS通过。19:50收尾核验5条PG原文180751字节及3个结果摘要全部匹配，仍3条命令/0条交易发布；接收器running、游标不变，生产API/worker原PID未变。

当前仅保持两个独立进程运行，没有安装cron或自动重启。`/v1/status`中的证券服务/worker依赖缺省不代表这个只读终端取得证券执行能力；期货数据可用性以 `/v1/futures/terminal` 的连接/账表状态和PG独立capture health为准。Redis noeviction/AOF写状态正常，但maxmemory=0、物理容量未知，仍不是断电或长期容量认证。

**下一项：** Relay继续固定版本稳定性、事实业务关联及新会话查询安排；OC保留既有程序和XADD交付边界，不重复三查询转换、不新增确认协议或授权门禁。当前新会话/部署版本变化不能自动计作固定版本完整交易日通过，CFFEX三日日盘、生产资金/风险/硬件采集等未验项仍保留。

## 12月1日终端事实视图已接线

**Relay前端源码完成，未部署到生产页面。** 复用已有`/v1/futures/terminal`的`facts_ready/facts`，没有改OC wire、查询调度或授权，也没有向柜台追加查询、结算或报撤。

- 订单/成交/资金事实独立显示原生总数、收齐数、已映射和待核验数；支持分页、排序和待核验筛选。逐行可展开观测ID、命名SDK成员hex、原生字段摘要、已知值及原始质量原因。展示JSON会格式化，SDK成员字符串/摘要保持原值，不冒充Redis整条body的原始字节导出。
- 缺SysID不补委托身份，未知成交类型/BizType有明确提示；`values=null`保留原生记录，未知金额显示`--`，实际0仍显示0，已知十进制价格/金额保持接口文本精度。包括mapped在内仍显示“未用于账本 / 风控”，不因展示改变业务资格。
- 事实订单和本地委托使用独立视图，不互相合并、不把观测ID当经济去重键。事实表没有撤单入口；本地委托沿原关联和权限检查，未改执行模块或开放任何交易权限。
- 原文已收但结果未持久化、历史会话、完整空、分页未完整和读取失败分别显示。失败不能沿用旧行或显示为0条成功；新查询不回退旧标准快照。相同查询的原文展开在定时刷新后保持，换账户/查询不串用原文。

新增7项JS单元测试；全部72项JS单测、`cmd/relay-docs`/`internal/futures`/`internal/api`回归通过。浏览器验证使用明确的虚构账户/原生字段夹具，所有API拦截、写请求0，不接Redis或柜台；1600x1000及390x844覆盖23行分页、筛选、长原因/HTML转义、原文保留、资金精度、未知费用、空/失败/不完整、跨账户，以及既有标准查询/命令历史未回归。

```bash
go build -o .runtime/relay-docs-facts-preview ./cmd/relay-docs
.runtime/relay-docs-facts-preview -config tests/fixtures/futures_terminal_ui.yaml -addr 127.0.0.1:19194
# 独立终端执行；Python环境须已安装Playwright及Chromium。
python tests/integration/futures_query_facts_smoke.py --base-url http://127.0.0.1:19194
python tests/integration/futures_command_history_smoke.py --base-url http://127.0.0.1:19194
node --test tests/unit/*.test.cjs
```

预览端口仅本机监听，不使用生产配置；空配置本身没有真实账户数据，浏览器回归通过拦截注入合成数据。截图和结果在`outputs/recovery/futures-query-facts-20261201/`，不入Git。Go静态资源内嵌，修改后需要重新构建预览，不把旧进程截图当成新布局验证。首次后台预览未保持运行而发生连接拒绝，随后启动隔离预览完成复验；不是OC或业务API失败。

**双方下一项：** OC无需为页面改协议、重启或重发三查询；当前转换交付已收口。Relay后续把独立TEST终端接到已验收的新库/持续收件配置，沿保留位点续读，当前生产API仍不切换。资金范围/未知成交的业务解释、固定版本稳定性与CFFEX/生产验收继续分开，不能把前端可见等同正式入账。

## 12月1日晚间r29三查询现场验收通过

**新会话的三查询事实交付、Relay主动发布、Redis原文收件及隔离落库通过。** 本节取代下节17:38时点的“当前连接阻断”和“恢复后再查询”。这不是标准业务快照、资金风控或生产稳定性通过；不以本轮重启后成功推断此前认证失败的根因已修复。

### 实际绑定与执行

用户/OC报告重启后，Relay于18:25北京时间独立核验新鲜心跳：`test / ctp_1022 / gateway=600102001 / account=600102001`，session=`ctpproc-f2a89d7d174602717d5e61deb5b1f119`，代次1，TradingDay=`20261201`。run_id=`8a2a2b3e3da6a0a1715414b8f0e6f991cc154a28`及epoch=`feitai-test-12a8e30174034e609f08a1781939557c`未变。登录、查询及恢复就绪，blocking=0；本轮没有独立读取远端PID/exe或结算SDK审计，不提升这些验证标志。

采用新隔离库`relay_ctp_feitai_r29_20261201_test`和既有TEST PG实例，先建立本轮reply/event接收起点，再通过现有`CommandStore.Register / PublishTestQuery`登记并串行发送三笔新命令。使用明确的15秒TEST查询心跳上限，未放宽报撤/行情/命令有效期，未手工XADD绕过登记。每项facts_ready且命令组无积压后才继续下一项，没有自动重发。

| 查询 | message_id | 命令entry | reply entry | 回包时刻（北京时间） | ticket / SDK请求 |
| --- | --- | --- | --- | --- | --- |
| 订单 | `relay-feitai-r29-20261201-1-1796121066166077845` | `1796121066266-0` | `1796121067293-0` | 18:31:07.238 | 1 / 4 |
| 成交 | `relay-feitai-r29-20261201-2-1796121080550295346` | `1796121080667-0` | `1796121081212-0` | 18:31:21.177 | 2 / 5 |
| 资金 | `relay-feitai-r29-20261201-3-1796121088968174105` | `1796121089085-0` | `1796121089668-0` | 18:31:29.649 | 3 / 6 |

三项reply均为一页完整结束，query_evidence报告同步返回0、callback_error_id=null、snapshot_applied=false。这里的SDK值来自真实reply，不冒充独立本机SDK审计。

### 收件结果与边界

| 查询 | 完整覆盖 | mapped / unresolved | 未知项处理 |
| --- | --- | --- | --- |
| 订单 | 30 / 30 | 26 / 4 | 四行缺SysID且未关联，原生身份/数量/状态保留，不补gateway_order_id |
| 成交 | 18 / 18 | 5 / 13 | 十三行unknown_trade_type保留，不推断普通成交或重复入账 |
| 资金 | 1 / 1 | 0 / 1 | unknown_biz_type保留数值和未知范围，不作已核验可用资金 |

- 三条命令及三条reply与当前Redis相应key/entry/body逐字节一致；reply共173893 UTF-8字节，PG原文及结果SHA核对通过。原生字段摘要、严格公共facts schema、source_index连续覆盖、观测ID唯一及所有行资格隔离通过独立复核。
- 三批均`facts_ready / raw_completed=true / facts_complete=true`，`Snapshot=nil`，整批及每行`ledger_eligible/risk_eligible=false`，包括mapped行也不自动入账。正式快照、交易观察及本轮交易发布表均0行；这不是柜台空仓或无订单证明。
- 18:32:46复查两个OC命令组均pending=0、lag=0；这是Redis组观测，不冒称已直接读取OC本地持久ACK。最新心跳18:32:43.106同session/代次/交易日，三个accepting均true、恢复清楚，pending/deferred/blocking均0。未把历史submit/cancel累计数当作本轮交易。
- 当前30/18/1是这次新查询的实际结果，下节85/42/1是早间自测材料，不要求两次样本行数相同，也不追补旧TEST历史。本轮不宣称独立证明柜台跨时段历史完整性。
- 新库明确保留两个真实尾记录作为验收起点，隔离原因为`acceptance_baseline_boundary_not_business`；不是两条新业务失败。旧库、旧receiver和OC状态未修改，未将OC自测命令倒填为Relay发送。

私有现场证据在`.runtime/feitai-test/r29-session-20261201/`：接收配置、起点、三条命令/发布证明、worker原日志、`original-replies.csv`及逐次verification。最终`verification-20261201T103246Z.json`包含完整收尾心跳及组状态；CSV中body为base64原字节，不重新排版。资料不入Git。首次独立CSV复核碰到Python默认128KiB字段上限，显式设1MiB后复核通过，不是消息或schema失败。

本轮专用Relay捕获进程已SIGTERM正常停止，数据库及owner/cursor保留，health=`stopped`；reply cursor=`1796121089668-0`，event cursor=`1796038691063-0`。**这不是已部署的全天收件服务**，下一窗口应从这些真实位点续接并核验实际会话，不重复初始化或重新发送本轮命令。OC未停止/重启，生产API/worker未部署或切换，没有新结算确认、报撤或平仓。新解析代码已用于本轮独立TEST进程，不表示生产API已升级。

### 下一步直接推进

1. **OC三查询转换项收口。** 不需要再次改schema、重复候选、重启或重查同样三项来凑验收。可按上表在现有审计中关联本轮请求；不要求新大材料包，也不新增下游确认。
2. **Relay补事实使用界面与关联。** 后续迭代提供终端专门事实视图、当前新旧快照区别和未知原因；先展示/留证，不把facts_ready升级成资金风控或正式账本资格。本轮未部署这项前端能力。
3. **稳定性和真实业务验收另列。** 本轮只证明短窗口三查询端到端可用；此前认证ErrorID7的根因、暂时故障恢复、固定版本完整日盘、CFFEX三日日盘及生产资金/硬件采集仍未证明。待约定下一窗口先恢复持续收件，再按原业务清单推进，不增加OC审批、存储平台或夜盘，也不为本轮查询再做报撤。

本轮复核使用现有Go接收/发布/解析实现和公共facts schema。以下三包定向回归及`git diff --check`通过：

```bash
go test ./cmd/relay-ctp-query ./cmd/relay-ctp-worker ./internal/futures
```

## 12月1日r29验收：事实链路通过，现场连接阻断

**以下为12月1日17:38以前的历史核验；新会话和三查询现场结果见上节。** 当时r29三查询材料及Relay隔离落库通过，在线能力因连接阻断暂不通过。本节替代更早“OC待实现转换/待固定版本”的安排。没有新的协议修改要求，不因旧TEST连续性补账；当时问题来自r29会话在成功采样之后的连接状态变化，不套用r6/r13旧故障。

### 已验证范围

入口为`reference/oc_ctp_feitai_r29_acceptance/handoff.json`，报告源码`3bcc86955148f5927962992f33101f4fd95d8bd6`。23项文件摘要及公共facts schema原字节一致；运行程序指纹由用户/OC报告，Relay没有读取宿主机exe。

| 项目 | Relay独立结果 |
| --- | --- |
| 真实运输原文 | 3条OC自测命令、4页reply，7处key/entry/body与当前TEST Redis逐字节一致；4页合计460346字节 |
| 订单事实 | 85行、两页；mapped64/unresolved21。19行未关联，另2行是已有本地ID但无SysID的拒单事实，保留原ID和缺失原因 |
| 成交事实 | 42行；mapped22/unresolved20，20行TradeType=00保持未知，不生成普通成交身份或入账 |
| 资金事实 | 1行，BizType=00保持null及未核验范围，原数值可见，不进入可用风控资金 |
| 分页及存储 | 原文、已知值/原生hex一致性、全量覆盖、乱序/重复页、重新打开投影器与PG持久结果通过；三批均facts_ready，Snapshot=nil、正式快照及交易观察表0行 |
| 心跳样本 | 452条原body/长度/摘要与严格解析通过，06:36:13.717至07:14:58.905北京时间；producer最大间隔5570ms、Stream最大间隔5602ms。Redis时间跨度2325.221秒，producer跨度2325.188秒，不能混用时钟 |

本包无独立SDK原始请求审计、无直接读取OC持久ACK的证据，相关verified标志不提升；PEL=0不是独立ACK审计。OC报告150项回归通过，不写成Relay重跑OC全套测试。内嵌原生字段校验不是第三方柜台签认，也不证明完整日盘稳定性。

### 当前阻断及OC唯一现场待办

2026-12-01 **17:33及17:38北京时间**，Relay只读核验TEST路由`ctp_1022 / 600102001`：run_id仍`8a2a2b3e3da6a0a1715414b8f0e6f991cc154a28`、epoch仍`feitai-test-12a8e30174034e609f08a1781939557c`。同一session `ctpproc-15f8fe85accc6abb2a0346b3a67e0e6e`已为**代次2、TradingDay=null**，最新心跳新鲜，但broker_ready及全部accepting=false、transport_recovery_clear=false，原因`assessment_broker_session_failed`。pending/deferred/blocking回调均0，journal 7049216字节且未满额，不据此推断柜台无持仓。

从材料结束点至17:38的7429条保留心跳中，关键状态变化为：

| 北京时间 | entry ID | 原始状态 |
| --- | --- | --- |
| 09:05:47.311 | `1796087147315-0` | 代次1、broker_not_ready，柜台未就绪 |
| 09:15:20.171 | `1796087720175-0` | 代次2、recovery_blocked、assessment_broker_session_failed |
| 17:38:31.053 | `1796117911056-0` | 同代次2仍阻断，心跳继续发送 |

**OC只需核对这次09:05至09:15的原生断连/重连、首次失败reason/stage/request及相邻日志。** 当前证据不能把原因定为断网、认证、TradingDay变化或柜台拒绝；无需为了反馈重启、结算、重查、扩容或清状态，不需要新大材料包。若是可恢复连接故障却持续锁存，先定位对应分支，再给最小修正及固定版本。保留当前持仓、订单及执行未知；无需重新提交三查询候选。

本轮在线操作只有只读检查，零新命令、零Redis写入。私有原文证据在`.runtime/feitai-test/r29-inspection-20261201T093306Z.json`及`r29-inspection-20261201T093837Z.json`，不入Git。生产API/worker没有切换或重启。

### Relay已补齐的接线

- 修正facts解析将“无SysID”强制等同“无本地身份”的限制。允许已提供合法本地gateway_order_id的unresolved事实，仍要求missing_order_sys_id；空SysID不能生成external-ctp-v1身份，不能把该行升为mapped或正式入账。对已知本地ID的接收不是独立证明其经济关联。
- `TestQueryTarget`增加可选`query_heartbeat_max_age_seconds`，显式整数1..15，仅TEST且authorization_owner=relay的execution查询使用。下一次本路由三查询可以配置15，以匹配OC固定5秒心跳；省略保持原行为，不改变其他模式/生产/报撤的门限，不改变行情新鲜度、命令有效期或授权。策略随查询发布目标持久化，原子发送仍检查真实最新心跳、来源、epoch、session、代次及TradingDay。阻断心跳不会因阈值改变而放行。
- 新增私有r29包可选回归：公共schema、摘要、原文解析、三查询PG持久结果及心跳采样统计。私有行不复制到Git，原标准schema/wire及账本规则不变。源码修改尚未部署。

### 恢复后执行

只在实际新鲜broker/query/recovery就绪后，用真实session/代次/TradingDay建立本轮TEST接收目标和验收起点，保留原路由/epoch，不补旧历史；独立接收器先就绪，Relay再登记三笔新身份的订单、成交、资金查询，逐项完整成功后继续。成功标准是事实完整、隔离正确及Relay真实发布/收件链路闭合，不把OC自测命令倒填到在线Relay账本。任何查询失败或连接再次阻断即停止追加。

不为这轮查询验收重做报撤、确认结算或自动清仓；专用前端事实视图、资金业务范围、未知成交语义、完整日盘/CFFEX三日及生产验收仍分别待办，不增加夜盘或OC下游确认。

复现（临时PG自动清理，不使用在线库）：

```bash
RELAY_OC_QUERY_FACTS_ACCEPTANCE_DIRECTORY="$PWD/reference/oc_ctp_feitai_r29_acceptance" \
  .runtime/ctp-contract-venv/bin/python -m unittest discover -s tests/ctpcontract -v
RELAY_OC_QUERY_FACTS_ACCEPTANCE_DIRECTORY="$PWD/reference/oc_ctp_feitai_r29_acceptance" \
  scripts/test-futures-postgres.sh -run 'TestOCPrivateQueryFactsAcceptance|TestQueryFacts|TestQueryHeartbeatExplicitTESTAge|TestQueryAgeDoesNotChangeOtherModesOrTrade'
```

PG工具链非默认路径时设置`RELAY_TEST_PG_BIN`。全量Go、122项Python合约、Go vet及上述隔离PG/race复验通过；未执行新的业务Redis写入/原子发送或柜台测试。新增回归过程中修正了目标结构体初始化、测试指针类型和采样时钟比较，不把这些测试开发错误算作OC线上故障。

## 11月30日三查询候选已接线：OC直接实现并固定版本

**本节替代下方“待三条候选/Relay未支持”的状态。候选通过，Relay源码接收与隔离已完成，尚未部署或在线验收。** 无需再次原则回签、不需要源码或二进制互传；旧TEST连续性不再追补，从后续选定稳定版本建立新验收起点。当前真实持仓、活动单和未知执行不因历史豁免被清零。

已核验`reference/oc_ctp_query_facts_candidate_20261130/`的5项摘要，4页共112行与r26选定原生审计的命名字段和采集时刻逐行一致：

| 查询 | 完整覆盖 | 已映射 / 待处理 | 接收结果 |
| --- | --- | --- | --- |
| 订单 | 73行，64+9两页 | 56 / 17 | 缺SysID的17行保留原生标识、状态和数量，不补gateway_order_id |
| 成交 | 38行，一页 | 18 / 20 | TradeType=00的20行保持未知，不补普通成交类型或fill_id |
| 资金 | 1行，一页 | 0 / 1 | BizType=null，真实金额保留、scope_verified=false，不作风险资金 |

### 交给OC的最小契约

- 公共schema：[`testdata/ctp/query-facts.schema.json`](../testdata/ctp/query-facts.schema.json)。旧`query-page.schema.json`及`query-page-fill-v2.schema.json`未放宽。原动作和`cmd.query -> reply`不变；按候选新增`order_facts_page/fill_facts_page/asset_facts_page`及`representation=ctp.query_facts.v1`，仅TEST接收。
- `partial/completed`仍只表示分页。所有页携带一致的whole_result覆盖数；全部页连续、source_index覆盖0..N-1、观测ID唯一后才算事实收齐。保留已知字段、原生hex、fields_sha256及逐行quality；观测ID只用于本次查询事实，不作为经济成交键。
- `standard_status/standard_reason`保留转换结果；每行及整批`ledger_eligible/risk_eligible=false`，`snapshot_applied=false`。**包括mapped行在内，本表示的所有行都不自动入账或提高可用资金。** 原标准查询/实时事件路径保持不变，不双写两笔经济成交。
- 候选四页无需改写；已知成交可以沿用原结构，不强加native_trade_type。未知类型为null，未知订单ID省略，不能用假ID通过旧schema。字段无法准确映射时允许values=null并保留原文及unresolved原因，不丢行后声称完整。
- 公共schema同时收紧了计数、摘要/ID结尾、成功请求身份、eligibility及失败组合；跨页覆盖方程、原生/已知值一致性由Relay解析器再检查。失败不带items/chunk/coverage，不补空成功；未执行段SDK值保持null。恢复时执行结果未知沿既有startup_recovery语义保留raw_completed=null，不补false。可继续使用既有标准失败reply，不要求为失败重建一套协议。
- 可选output_complete若出现，成功事实页为true、失败为false；该字段不能替代Relay实际收齐分页。四条已交候选未使用，不要求新增。

Relay复用现有原文收件、回复结果表和分页组装，内部/API状态为`facts_ready`并单列`facts`，不是新增wire状态。不会生成标准资金快照/订单成交账本，不用旧快照掩盖当前未知结果，不提升独立审计标志。终端后端已能返回单列事实；**前端专门事实视图仍待后续迭代，不能称线上页面已可查看。** 不新增数据库、下游确认或恢复平台。

### 双方下一步

1. **OC现在接转换。** 用同一批73/38/1原始行离线运行实际分页/编码器，覆盖正常/未知、完整空、失败、重复输入和旧标准输出回归；固定提交及现有发布包即可。不要为做样例重查柜台，不重复整套报撤，不回补历史。
2. **先对齐发布，再做一次短联调。** OC给出实际版本和新鲜session/代次/TradingDay；Relay部署独立TEST收件解析、登记新验收起点后，逐项发送订单、成交、资金三个新身份查询。验收完整覆盖、原文与未知项隔离，不把facts_ready等同标准转换或资金风控通过。本轮没有启动、查询、结算或交易操作。
3. **心跳配置单独对齐。** 已收到OC固定5秒心跳、建议Relay陈旧阈值15秒及尊重stream_max_len配置的说明。Relay本轮未改现有5秒发送证明或生产配置；下一实际发布窗口前，只对该TEST路由显式对齐心跳时效，不同时放宽行情新鲜度、命令有效期或业务授权。无需OC再做一层审批。

### 验证与复现

全量Go测试、121项Python合约测试（含这4页私有候选）及Go vet通过；隔离PG/race覆盖原文持久收件、乱序分页、重复/重新打开、迟到冲突撤销，以及事实不能进入标准快照/交易账本。旧标准解析和存储回归同时保留。首次新增测试编译因未用导入失败，移除后复跑通过；系统Python缺jsonschema，改用已有合约虚拟环境，不修改系统依赖。

```bash
RELAY_OC_QUERY_FACTS_DIRECTORY="$PWD/reference/oc_ctp_query_facts_candidate_20261130" \
  .runtime/ctp-contract-venv/bin/python -m unittest discover -s tests/ctpcontract -v
RELAY_OC_QUERY_FACTS_DIRECTORY="$PWD/reference/oc_ctp_query_facts_candidate_20261130" \
  scripts/test-futures-postgres.sh -run 'TestQueryFacts|TestOCPrivateQueryFacts'
```

PG工具链非默认路径时显式设置`RELAY_TEST_PG_BIN`；测试使用临时隔离PG并在结束后清理，不使用运行中数据库。私有材料不入Git，无业务Redis写入、无环境切换或部署；OC材料仍标runtime_enabled=false，离线候选通过不等于真实主循环已发出新表示。

## 11月30日r26独立复核：从稳定版本开始验收

**用户最新决定优先于下方历史待办：旧TEST版本的连续性和数据完整性不再作为联调前置，不补历史账、不要求修复旧DLQ/心跳位点缺口。后续从双方选定的稳定版本建立新验收起点。** 保留现有文件即可，不因此删除OC防重/执行未知/结算记录，也不把旧测试豁免解释为当前空仓或自动平仓授权。生产数据完整性要求不变。

结论：r26可以作为有人值守TEST联调的候选版本，现有Relay解析没有发现新的wire不兼容；**尚不能作为完整账户查询或生产稳定版验收通过**。OC最新提出的三查询修复方向认可，不再重复登录、超时排查或旧材料回签。下一固定版本应包含最小事实表达修正，先用已有回包离线对照，再做一次Relay链路验证。

### 已独立核验

材料为`reference/oc_ctp_feitai_r26_acceptance/`，r26源码标识`0a21938b44dc35a1075cc4806f7ebc83a16ce86a`。运行程序摘要由用户/OC报告；Relay没有读取远端exe，不把材料摘要当远端版本独立证明。

| 项目 | Relay结果及边界 |
| --- | --- |
| 材料完整性 | 55项文件摘要通过；79条选定审计摘要、56处相邻链接通过，另1条identity checkpoint摘要对象不属于审计链；不宣称完整审计链/归档文件核验 |
| 命令与输出 | 18命令（8查询、6报单、4撤单），31输出（18回复、13事件）；原文与所选发布审计及当前Redis相应key/entry逐字节一致，18条本地ACK审计关联成立，不冒称直接读取OC SQLite |
| Relay解析 | 心跳、18命令、31输出通过既有解码和回复组装；两次持仓成功5/6行、三次事实查询成功，订单/成交/资金三条失败保持失败 |
| 事件及存储 | 13事件在正序、逆序和重复输入下均投影为6订单、2成交/合计3手，终态3撤成/2拒单/1全成；隔离PG逆序落库、重新打开存储、重复输入均不重复记账，原payload不变 |
| 原生执行关联 | 9条SDK交易请求审计的原价、原量、合约、方向、开平与命令一致；另一笔对已成交目标的撤单是本地拒绝、未调用SDK，不能算柜台拒撤验收 |
| 三查询完成度 | 订单73行、成交38行、资金1行均有原生完成和末页；当前失败是标准转换，不再按旧版timeout处理。raw_application=applied不能替代标准快照成功 |

2026-11-30 20:27:11北京时间只读核验：新鲜会话`ctpproc-d654fa8cd88f6181aaa0f8b0822f4129`、代次1、TradingDay20261130，broker/query/recovery就绪，三个accepting均true、blocking0。只是该时点柜台能力观测，不是Relay新授权。
run_id为`8a2a2b3e3da6a0a1715414b8f0e6f991cc154a28`，epoch仍`feitai-test-12a8e30174034e609f08a1781939557c`，检查前后来源一致；本轮未自动接管旧receiver。原文证据在`.runtime/feitai-test/r26-source-20261130T122712Z.json`，不入Git。

当前独立TEST库仍是旧6笔查询，没有这18笔OC自测的Relay发布登记。上述落库是在一次性隔离PG，不把OC自测倒填成Relay真实发单。后续建立新验收起点并接好收件即可，**不要求补登记、回填旧Stream或恢复旧收件缺口**。

### 双方直接下一项

1. **OC交三条最小JSON并实现转换。** 复用已取得73/38/1行，不重新向柜台采样：订单17条无SysID保留原生身份/状态/数量并标外部待关联；成交20条TradeType=00保留价格、数量、原生身份和未知类型；资金BizType=00保留真实金额，业务范围未知。未知值不填默认，不为通过旧schema生成假gateway_order_id。先固定兼容表达，不直接把所有旧标准字段改成任意nullable。
2. **Relay同步schema、解析及隔离。** 查询是否完整/分页是否结束、逐行转换质量、能否进入账本或风控分别表达；提供覆盖计数及每行稳定观测身份，观测ID不能当经济成交去重键。未知资金只可展示/留证、不作为已核验交易资金；未知成交不自动计作普通成交，后续明确语义也不能与原DLQ/查询重复入账。`partial`继续只表示分页未结束。当前源码未放开这三类新表达，收到候选后直接做对照测试，不再进行原则回签。
3. **固定新版本做短联调。** 使用既有账户/路由，明确稳定版本、真实session/交易日和新收件起点，实际当前持仓/活动单单独核对。先由Relay登记三项新查询，完整原生覆盖和未知项隔离通过即可，不为了查询整改重复整套报撤。既有m2701 DCE新增多头3手及查询中的j2701多头冻结2手不能因历史豁免被清零；不自动撤单或平仓。

需要OC顺手收敛的配置项：本次启动审计configured_heartbeat_seconds=1但实际heartbeat_seconds=5；Relay现有execution查询/交易发布证明最大5秒，留给网络/调度抖动的余量不足。建议恢复实际1秒或双方显式对齐频率与陈旧判定，不新增OC业务授权、命令TTL或复杂门禁。output_stream_max_len=100000亦应明确为运维保留配置，不静默覆盖；**旧流截断不再追补，也不因旧位点缺失阻止新版本验收。** Redis之后的续收/保留仍归Relay/运维，OC的交付终点仍为XADD成功响应和entry ID，无下游确认接口。

### 尚未证明与复现

材料仅提供约121秒稳定性采样；145项CTest等是OC摘要及日志指纹，原测试日志未随本包提供，Relay未重跑。尚未证明本版现场断连/重启、柜台拒撤、平仓、完整日盘或CFFEX三日验收，不拿DCE测试替代生产资金/目标市场验收。成交原生日期20251230与本会话TradingDay20261130不同，作为TEST原始异常保留，不改写日期，不把历史语义核实变成下一轮基本联调前置。不增加夜盘任务。

新增只读复核器及私有材料可选回归，材料/凭据不入Git；Go测试只用隔离库，不连接柜台或Redis：

```bash
python3 scripts/audit-ctp-acceptance.py reference/oc_ctp_feitai_r26_acceptance
python3 -m unittest discover -s scripts -p test_ctp_acceptance_review.py
RELAY_OC_ACCEPTANCE_DIRECTORY="$PWD/reference/oc_ctp_feitai_r26_acceptance" \
RELAY_OC_REVIEW_NATIVE_BROKER=1022 RELAY_OC_REVIEW_NATIVE_USER=600102001 \
RELAY_OC_REVIEW_NATIVE_INVESTOR=600102001 \
scripts/test-futures-postgres.sh -run '^TestOCPrivateAcceptancePacket$'
```

若系统未安装PG服务器二进制，用`RELAY_TEST_PG_BIN`显式指定现有服务端工具链；首次默认路径预检未通过，指定本机已有工具链后隔离PG/race复验通过。测试后临时PG停止并删除，不操作独立TEST或生产库。本轮没有切环境、部署、重启OC、确认结算、发布查询/报撤或修改线上状态。以下为历史过程，不再执行旧版本补连续性的待办。

## 11月26日诊断版已复测：只核对本次SDK3

本节替代下节的打包/部署/待发查询安排。`oc_ctp_9ab77a0_release_20261126`外层9项和内层5项摘要通过（有重叠），14项CTest、2项非PIE sanitizer及43项安装测试原日志已核对；不是Relay重新执行OC测试。用户/OC已确认9ab77a0运行指纹，Relay不接收二进制、不再索取同一发布材料。`lock_wait_us`从锁前glog调用返回后计到取得会话锁，不含入口日志I/O；同步日志/采样限制继续保留，不新增诊断平台。

Relay已核验真实新session=`ctpproc-2f6b2f19a65cfe5a69fbd047d266843c`、代次1、TradingDay20261126。21:02:21.378至21:11:02.486前415条心跳连续，最大消息时刻间隔1810ms，无runtime_blocked_reason；最新broker/query/recovery_clear=true、blocking0，结算/报撤false。不是仍停在journal_open，也不把历史r13故障算到本版。

独立TEST接收及结果解析目标先沿原位点切到本会话，之后按用户授权实际发布唯一新持仓查询：

| 项目 | 本次值 |
| --- | --- |
| message_id / PG command_id | `relay-feitai-9ab77a0-20261126-1795698381955009558` / 6 |
| 命令 entry / 发布时刻 | `1795698616802-0` / 北京时间21:10:16 |
| ticket / SDK请求 / 同步返回 | 1 / 3 / 0 |
| reply entry / produced_at | `1795698632081-0` / 21:10:32.066 |
| 结果 | failed / QUERY_FAILED / query_not_complete_success |
| 原始完成证据 | raw_completed=false、snapshot_applied=false、callback_error_id=null，无成功items/末页 |
| 原文 | 1120字节；SHA256=`2fec7540818d400bd42887f784b9a9b5ebfb932f84c01d10d240b56db16af9fd` |

失败原文和结果已落PG；累计6条命令/6条reply与Redis逐字节一致，查询组pending/lag=0。进程仍查询ready，不追加资金、结算或交易。Redis PEL归零不是OC本地持久ACK的替代证明，`native_audit_verified=false`保持。

**OC现在只需核对这笔已有请求：** 找到对应SDK3的`[CTP query ingress]`锁前与锁后同ingress_sequence记录、lock_wait_us、实际匹配/迟到分支、真实行/末页及原请求/结果；附本笔发布确认和持久ACK摘要即可。无入口日志时说明所查文件与时间范围、采样/输出边界，不能直接断言柜台未回调；有入口无锁后则检查本地等待路径。可用现有账户/接口及上述时间窗口请飞泰协查，不预判责任。本清单不授权重启、重查、结算或报撤，不要求整库、新协议或再次打包。

21:06首次登记后发布前检查曾关闭；Relay已核对没有publication attempt、Redis仍旧5条，21:10重新只读检查通过后显式发布同一尚未发送的命令，身份/原文未改、实际只有一次XADD。初次检查未保留细分原因，不猜成柜台错误；没有放宽门禁或重试未知发布。详细取证、原位点和Relay后续DLQ收件责任见[第27节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#27-9ab77a0诊断版交付与单笔持仓复测)。生产API1104025/worker1103954及3户权限未变。以下章节保留历史过程。

## 11月26日锁前诊断已固定：进入诊断包准备

收到OC固定提交`9ab77a0369fa400ab2474aaac7297d7e726ead0f`的说明。本节替代下节“补锁前诊断”的开发待办，**可直接准备原目录代码升级包，不再扩展诊断功能或重复原则回签。** 本次只有用户转交说明，Relay本机未找到对应`paired-example.log`、CTest及sanitizer日志，以下实现/测试结论均为OC报告，不能写成Relay已独立验收。

OC报告已覆盖四类查询、合约查询和通用错误的锁前入口/锁后关联；入口仅使用回调实参及固定进程session、observed_generation=null，锁后记录实际代次/匹配和单调等待时长。每SDK线程固定六槽采样，不改变业务行处理；ingress_sequence仅为进程内诊断关联，不能替代业务ID、请求号或连接代次。14项定向CTest、2项非PIE sanitizer、构建/help通过及30206us离线锁竞争样例均不是飞泰现场证据，**本笔timeout根因仍未知**。

同步glog可用于本轮有限诊断，不要求为此另建异步日志平台。但其I/O可能阻塞，采样/尾部遗漏仍有边界；没有入口日志依然不能单独证明SDK没有回调。交付说明应注明lock_wait_us的计时区间是否包含入口日志耗时，避免将日志耗时全归因于互斥锁；这是解释观测的口径，不新增业务门禁或wire。

下一步按现有流程推进：

1. **OC准备包。** 固定上述源码，复用原安装器与SDK，提供包/运行程序摘要和既有离线预检结果。已有配对样例/测试摘要随小型交接附上即可，不重新生成大材料、整库或交换私有配置；二进制只交用户，Relay不接收。当前未有新包或部署，不自取新版本名。
2. **用户安排原目录升级。** 在明确的TEST维护窗口正常停旧、保全当前state后覆盖代码，保留原`ctp_1022 / 600102001`、SourceID/run_id/epoch、组、SQLite、flow、身份、原输出和结算记录。不能新目录初始化或清pending；升级包不自动启动。实际启动由用户安排，本轮说明不触发重启、登录、结算或报撤，当前r13继续运行。
3. **Relay对齐后复测。** 收到实际运行程序指纹、新session/代次/TradingDay与新鲜broker/query ready后，先沿原owner/cursor对齐独立TEST接收及结果解析目标，保留旧5查询归属；不能只确认XREAD在跑就认为新会话结果可处理。窗口明确后登记并发送一笔全新身份持仓查询。完整成功才安排一笔资金；失败则停止追加，按同一请求的锁前/锁后/SPI/末页及原reply定位。旧命令不重用、旧超时不被新结果覆盖，结算/报撤不随诊断复测开放。

有锁前无锁后记录时先检查本地等待路径；有锁后记录时按真实匹配/迟到分支分析；无入口记录时先确认日志采样和输出链路，再结合飞泰对既有请求3/20:24:39–54的服务端记录，不能只凭日志缺失定责。无需先做全部DLQ经济关联或等Relay积压归零；XADD成功即OC投递终点不变。

**本轮只读状态（20:48:59，北京时间）：** 仍为r13 session=`ctpproc-702f710ebb53c39bf378db95234eacc7`、代次1、TradingDay20261126；hb-1179新鲜，broker/query=true、transport_recovery_clear=true、blocking0，pending/deferred13，callbacks40509/100000、文件429662208/536870912预警未满，结算/报撤false。未关联计数下降不证明查询已恢复或全部历史已入账。查询组仍5条、交易0、两组pending/lag=0，PG command5保持failed且native_audit_verified=false。原文在`.runtime/feitai-test/heartbeat-inspection-20261126T124859.981094734Z.json`；生产API1104025/worker1103954和独立TEST worker2414842未启停，本轮零新命令、零部署。下节为历史定位过程。

## 11月26日r13查询复核：补锁前诊断，不重查旧请求

本节替代下节“提供本笔请求/结果/ACK”的待办。`oc_ctp_r13_query_20261126`两项摘要通过；所报1104字节失败reply及SHA、session/代次/交易日、ticket1/SDK3/同步0与Relay留存原文和PG一致。OC已核对单次dispatch、发布及持久ACK，**该笔投递责任收口，无需重复交材料、整库或下游确认。** 宿主机原gzip未附，4条audit/2条SQLite记录的核验属于OC报告，Relay不冒称独立验证或将native_audit_verified改true。

持仓请求BrokerID=1022、InvestorID=600102001，其余筛选为空；原结果20:24:39.059至20:24:54.374共15.315秒timeout、rows=[]、last_seen=false、callback_error=null。不是空仓成功、BizType或标准化失败。**现有日志是在取得m_session_mutex并经QueryBook::row后才输出，没有日志不能区分SDK未进入SPI和锁前等待。** 此前“已补SPI入口诊断”的文字不构成锁前观测已经存在的证明。

OC直接推进以下最小开发，不再等待原则回签，运行中的r13先保持：

1. 在`OnRspQryInvestorPosition`及相关`OnRspError`取得会话锁前，记录实际入口时刻、原生请求号、是否有行/错误和末页参数；与锁后观测使用同一个可关联记录标识。仅使用回调实参和可安全读取的上下文，未知session/代次保持未知，不能为诊断无锁读取可变状态或杜撰字段。
2. 锁后记录单调时钟等待时长及已有matched/late/no_active_query/身份不符等实际分支。入口诊断须轻量、有界，不等待同一会话锁或在SPI内调用Redis/SQLite，避免日志又被原阻塞点遮蔽。取证范围、限流/丢诊断情况如实保留，不能据一份筛选日志声称“所有SPI均未进入”。保持既有15秒任务期限和未知不重发，不把本地timeout写成SDK请求已撤销。
3. 复用现有离线测试，至少覆盖锁被占用时锁前记录已可见、超时后迟到回调不完成新请求，并回归正常非空/完整空/错误末页。若发现具体锁/调度缺陷同时最小修正；不得仅加日志就宣告查询修复。交固定提交、简短测试结果及一份锁前/锁后样例即可，不新增wire、恢复平台或大材料包。

可并行请飞泰核查已有`ReqQryInvestorPosition`：原生BrokerID=1022、InvestorID=600102001、SDK request_id=3，调用前20:24:39.064、同步0为20:24:39.069，任务结束20:24:54.374（2026-11-26，北京时间）。请确认柜台是否收到及其响应记录；原生请求号只在本次连接内有意义，需结合账户/接口/时间核对。不要为协查重发，不预判柜台责任；本文件不表示已联系券商。

Relay保留本笔失败及ACK结论，停止追加资金/查询/报撤，继续原收件。锁前证据或柜台响应记录补齐后再判断是否需要固定诊断版本和一笔新身份复测；部署/启动与查询另行明确，不借旧命令重试。20:35:24只读心跳仍为同702f会话/代次1/TradingDay20261126、登录/查询ready、blocking0、结算/报撤关闭，累计5查询/0交易、PEL=0；生产与接收器未改。DLQ续收/分类仍是Relay待办，不转成OC等待落库，详情见[第26节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#26-r13查询结果与诊断盲区复核)。

## 11月26日r13现场：只定位本次持仓查询

15项材料摘要及拒撤原body兼容核对通过，r12的`native_trade_order_capacity / order_cache`首错已明确，不再索取旧首错或重复发布。用户转交宿主机确认PID2025265、运行程序SHA256与r13 c62af709相符；Relay独立看到新session=`ctpproc-702f710ebb53c39bf378db95234eacc7`、代次1、TradingDay20261126。20:21:48.792至20:27:57.404的前223条心跳连续，最大间隔2044ms，未见recovery_blocked，最新broker/query=true、transport_recovery_clear=true、blocking=0，结算及报撤仍false。不要继续排查已过时的“无新心跳”或将r12故障算到本版。

**本轮只发一笔新持仓查询，结果仍失败，已停止追加：**

| 项目 | 本次真实值 |
| --- | --- |
| message_id | `relay-feitai-r13-20261126-1795695878276624986` |
| 命令 entry | `1795695878951-0`，20:24:38发布 |
| reply entry / produced_at | `1795695894406-0` / `2026-11-26T20:24:54.389+08:00` |
| ticket / SDK请求 / 同步返回 | 1 / 3 / 0 |
| 结果 | failed / QUERY_FAILED / query_not_complete_success |
| 原始完成 / 标准快照 / 回调错误 | false / false / null |

OC下一项仅提供这笔现有request/result、新增SPI入口/锁后/匹配或迟到诊断、真实行/末页，以及发布确认/持久ACK摘要。若回调未记录或没有匹配，明确证据边界；不能凭同步0证明柜台受理，不能凭约15秒失败断言柜台未回，也不能套用资金BizType原因。不重新查询、确认结算、重启或发单取证，无需新大包。若代码定位到调度/关联缺陷，直接做最小修正，不扩协议/容量或另建恢复平台。

Relay已逐字节核对累计5条命令/5条失败reply与PG，当前查询PEL=0、lag=0；这不替代OC本地持久ACK核验。失败不生成空仓快照、自动重试资格或订单终态。原接收器已收到原文但结果解析绑定旧session，20:26仅正常重载独立TEST接收器为PID2414842，保留来源/epoch及cursor=`1795695894406-0`；结果现已解析落库，生产及OC未重启。资金查询未发。

Relay继续承担DLQ续收/分类，20:27:58观察Redis94641/PG11728，差82913条；不是OC等待PG确认的理由。新会话心跳仅本地完整留证，未推进PG的历史hb位点。固定样例回归与现场证据见[第25节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#25-r13新会话与单笔持仓复测)。以下为历史安排。

## 11月26日r12交接：先定位新会话原生回调首错

r12已固定`84dadbd115f3859b47544debf4fc6ea42b6d015e`；交付9项摘要、9项关键CTest及43项安装测试日志已核对，**不再要求重复提交/打包或旧r11查询材料**。发布物预期运行程序SHA256为`505b862fdeb5a17dce6d404c86a29cb377aad233fe608ef5892bc5c74076f1c1`；说明中的未部署是OC打包时状态，当前运行程序版本仍需宿主机核验，不能由新session或计数下降推断。

Relay于11月26日19:20北京时间独立读取原路由，最新session=`ctpproc-5d8c23148cb572b00b1200e8af75c0a9`、代次1、TradingDay=`20261125`，仍为`assessment_native_callback_failure / recovery_blocked`，所有执行关闭。已从11月25日22:52:55.438的hb-1连续核对799条：hb-798在23:16:12.421仍登录/查询ready，hb-799在**23:16:19.513**首次报告该故障，entry=`1795619779705-0`。callbacks67532/100000、file_bytes429821952/536870912均未满；blocking4097是回调分类计数，不是新交易数，也不足以证明队列溢出、等待超时或某个存储异常。

**OC下一项仅只读核对该次首错：** 确认当前PID/运行程序摘要对应r12；提供首次native callback失败的原始reason/stage、队列状态、retain/发布耗时及相邻审计。若没有记录耗时，明确缺失，不补造。重点检查既有摄取/保存/交付调度，不另建协议、扩大预算、清pending或重新登录取证。新会话query_commands_received=0；Redis累计仍为旧4查询/4失败reply、0交易，两命令组pending/lag=0，**不是Relay新查询触发**。没有首错证据前不把r11限额错误或旧SDK3 timeout/SDK4 -2作为本次原因。

新会话曾ready不代表现在可用。Relay保留原接收绑定、旧失败与新心跳原文；本轮不发送持仓/资金查询、结算或报撤，也不切生产。待本次故障定位并取得实际新鲜查询能力，再接下节已约定的一笔持仓流程，不重发旧命令。

DLQ实际82496条，PG11728条，差70768条仍归Relay续收/分类，原owner/cursor及位点原文已核对，不要求OC等待PG或重新保留已交付正文。全部历史回放是否完整仍未知；当前仅核对DLQ尾部3条原文与既有位点，不宣称全量落库。详情及本地证据见[第24节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#24-r12固定发布与新会话原生回调故障)。下节固定版本待办已完成，现场复测因本节新故障暂不执行。

## 11月25日r11修正复核：固定版本后直接复测

已核对`reference/oc_ctp_r11_callback_query_fix_20261125/`全部7项摘要；所交日志与25个不同定向CTest通过的汇总一致。**本批是r11基线上的未提交工作树，尚未打包/部署；Relay没有执行OC测试或审查其新源码。** 无需再索取旧两查询材料，也不扩协议、提高预算或增加下游确认。

- OC已定位并报告修正已交付凭证仍占回调额度的问题。`callbacks.used`改为排除严格有效的缩减凭证后的计费行数，不是累计回调、精确网络积压或Relay收件数量；其余正文及audit_only仍计数，凭证仍占文件空间。Relay已兼容该下降语义，额度变化不解除真实阻断、补齐对账或授权交易。
- OC另确认旧摄取顺序在保存失败前已移出队列，已改为先保存后移除。这是需要修复的可靠性缺陷；不能因此证明历史所有回调已留存，也不能承诺未落盘内存抵御强杀。保留旧失败与完整性未知，不要求伪造遗失原文。
- 查询部分补齐持仓请求字段、SPI入口/锁等待/匹配/迟到诊断和最多32项本地请求观察；**并未证明持仓超时与资金-2的现场根因已经解决**。这些观察不是完整SDK在途表，不形成新业务门禁，15秒期限及未知不重发不变。

**OC下一步只需提交固定修正、生成原目录正常升级包，回传提交/运行程序摘要及部署状态。** 用户安排升级前保全当前状态和未交付原文，沿原账户、来源、epoch、state和结算记录；不删除pending、不换路由。即使格式未改，总行数超过旧上限时旧r11也可能拒绝启动，不承诺仅替换旧程序即可回滚。Relay不接收二进制，也不要求再生成大材料包。

下一轮现场顺序已确定，不再做原则回签：

1. 升级后只读核对实际版本、新session/代次/柜台TradingDay、来源绑定、回调计费行数和文件预算，以及新鲜登录/查询能力。不能用旧8c516会话、旧ready或计数下降代替实际就绪；DLQ全部处理完成不是OC查询前置。
2. Relay按现有登记/发布链路只发一笔新身份持仓查询，OC保留对应命名请求、SDK返回、SPI入口/锁后/匹配原因/末页与原reply、发布及ACK记录。不重发此前失败命令，不同时发资金查询。
3. 首笔完整成功（含真实完整空结果）后才发一笔新资金查询；若超时、-2、身份失败或执行状态不明，停止追加查询，以这次新增诊断定位，不自动重查或确认结算。局部查询失败不应被扩为无关本地报撤的额外业务门禁；本次仍不发交易命令。

Relay继续负责Redis之后的续收、去重及原文隔离，OC责任仍止于目标XADD确认。上次观察的24480条DLQ收件差额未在本轮重测/消除，不转成OC等待落库。当前仅离线复核与回归，无现场升级/登录/结算/查询/报撤，生产保持原样。证据及验证边界见[第23节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#23-r11额度修正与查询诊断离线复核)；下节“检查是否计入凭证”等待办已由本次定位替代。

## 11月25日r11复核：直接修查询与交付计数

已收到`oc_ctp_feitai_r11_queries_20261125`。5项清单、13条audit摘要、10处相邻链接通过；两处缺口如实保留，不称全链。4条心跳/2条命令/2条reply与Relay独立原文一致，两条命令/reply与PG一致；各自结果、发布、ACK顺序和对应entry核对通过。**不再索取本批结果或重复生成材料。**

持仓SDK3同步0，原始状态明确timeout，17:58:38.509至17:58:53.680共15.171秒，无行/末页、callback_error=null；资金SDK4明确submit_failed/-2，13ms，请求BizType=31。不能解释为空仓、零资金、资金不足或BizType转换失败。ACK是OC原审计观察，不冒称Relay访问其当前SQLite；缺持仓请求结构体及逐条未匹配/迟到回调，仍不能证明柜台未响应或某一个本地过滤分支就是根因。

**OC下一步收敛为两项现有代码检查，可并行，不增协议/审批/恢复平台：**

1. 查询通路：检查原SDK3从发送到SPI回调入口、请求号/会话/代次匹配、结果收集/末页及poll超时的路径；核对SDK4返回-2时有哪些原生请求仍未完成。本地15秒任务失败不证明SDK已撤销旧请求，这是排查方向，不是既定根因。现有r11未记录的点只补最小只读诊断，保留SDK提交和回调原值、关联失败/迟到原因；不自动重查、不将晚到旧结果套给新命令，不靠延长超时/再次确认结算解决。
2. 投递容量：Relay沿完整新会话心跳观察到18:06:56.575首次`journal_callback_limit`，callbacks99995/100000（剩5），主文件493961216/536870912，query/trade/cancel全部false。请核对首次失败批次实际所需条数，以及已XADD确认、无本地未决关联的凭证是否仍消耗未交付额度；需要区分累计历史凭证与未交付积压。保持已约定投递终点，不提高上限、不删除未确认责任/防重凭证、不等待Relay确认。该错误晚于17:58/17:59查询失败，不能倒推两笔查询的根因。

18:23:58复查同一8c516会话仍存活并发布关闭态诊断，PEL=0，累计4查询/0交易；**不是可继续查询/交易的ready进程**。剩5条但下一批可能容纳不下只是待核假设，未取得具体失败批次，不能伪称计数应为0或擅自修改exhausted；Relay已经按runtime_blocked_reason/accepting字段关闭准入，无需新心跳协议。

Relay保持独立reply/event接收及已有失败记录；DLQ Redis36208条、PG11728条，24480条差额仍归Relay后续续收/分类，不是OC等待落库的理由。64MiB待处理预算未改，未伪造delivered或删除原文。此次不重启、登录、确认结算、再发查询或报撤；生产主服务不动。原文摘要、位点及证据见[第22节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#22-r11两查询审计复核与后续回调限额阻断)。下列待补这两笔结果及18:00在线ready状态已由本节更新。

## 11月25日r11现场：旧责任收口，定位两笔查询

用户确认r11已上线；OC补报PID2020344、版本`9ca0d5acb937`及运行程序摘要与发布值一致。Relay独立核对真实Redis/PG：旧成交查询的失败回执entry=`1795600487893-0`已落库，PEL=0；OC补报原命令entry=`1795529570277-0`的outbox/发布确认及本地acked=true、记录摘要通过。**旧查询投递/ACK缺口已补齐，不再要求重复材料、重发或重新升级。** 本地持久ACK和运行程序摘要为OC报告，Relay没有读取宿主机数据库或exe。

新session=`ctpproc-8c516a438e3d8984f97f5e1136d88ecf`、代次1、TradingDay20261125已登录，查询ready，结算/报撤false。Relay17:58、17:59分别新发持仓和资金查询；两条失败原文均已落库，命令PEL=0，进程持续心跳而非退出。不要继续排查已过时的“无新心跳/启动恢复阻断”。

**OC直接下一项只核对以下两笔已有审计，不增加审批、协议或存储机制：**

| 命令 | ticket / SDK请求 / 同步返回 | Relay已见事实 |
| --- | --- | --- |
| `relay-feitai-r11-20261125-1795600717789982823`，持仓 | 1 / 3 / 0 | 发布后约15.8秒失败，raw_completed=false、callback_error=null |
| `relay-feitai-r11-20261125-1795600746318608244`，资金 | 2 / 4 / -2 | 同步负码，raw_completed=false、callback_error=null |

请给原始请求/结果的state、实际行/末页、SDK提交/回调及迟到回调的对应时刻，定位未完成和-2，而不是复述登录状态。现有最新回复仅补了部署/心跳和旧ACK，**未包含这两笔新查询的诊断证据**。不能先断定第一笔是柜台超时、第二笔是BizType；不重启、重发查询、补默认字段或确认结算来取证。普通查询失败继续服务的行为保留，失败页不建空仓/零资金快照。

Relay继续原reply/event接收，新会话初始化不改写旧命令归属。18:00:53的DLQ为Redis21728条/PG11728条，新增10000条尚未全部落库；续收、内部分类及保留归Relay，不能要求OC等待PG确认或长期重复留正文。本轮没有变更现有收件容量/分类状态，没有把原文pending标成已处理。当前现场证据与位点见[第21节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#21-r11真实恢复与新会话查询)，以下为历史口径。

## 11月25日只读恢复失败兼容已就绪

收到`oc_ctp_feitai_r10_startup_20261125`，13项摘要及所交6条原始审计、两处相邻链接、2条SQLite document校验通过；原命令与Relay PG逐字节一致。**SDK4已明确属于旧成交查询，不再索取同一关联证明。** 旧dispatch保存同步0/原session及交易日，但没有ticket/result/outbox或持久ACK；不能猜ticket=2或补空成功。OC全量58017条的核验属于其报告，Relay本机只有选定摘录，不冒称独立验证全量。

Relay已补四类查询的`failed / QUERY_FAILED / failure_stage=startup_recovery`分支：未知ticket保持null，保留正SDK请求号、原session/代次/交易日及可空同步码，callback_error与raw_completed为null，snapshot_applied=false，无chunk/items。1136字节OC候选通过两份共享schema和Go解析；只产生历史失败结果，不产生快照、重试许可或新会话ready。before_enqueue和成功页校验不放宽，原命令登记/来源/关联仍检查。

09:32 UTC（北京时间17:32）仅更新独立TEST reply/event接收器，按原来源和持久位点接管，仍保留旧查询session归属。生产API/worker、388权限、OC进程和Redis命令未动；尚未收到这笔真实恢复失败回执。116项Python、Go futures/三个CLI及隔离PG回归通过。最新实读r10仍为eab6会话、recovery_blocked、柜台未就绪、命令pending1，不宣称修正版已上线。

**OC下一步直接固定现有修复并交正常升级包。** 使用更新后的[查询schema](../testdata/ctp/query-page.schema.json)及[fill-v2 schema](../testdata/ctp/query-page-fill-v2.schema.json)，不需要再次原则回签或重新设计协议。用户安排原目录停旧/升级，原scope/epoch/state/结算记录保留；按原message/entry保存真实失败结果、XADD确认后ACK，不重新调用该SDK查询。已保存结果优先原文重投，实际交易未知、来源/身份冲突、ACK不明仍单列，不能顺手解除。

升级后Relay核对该条真实reply/PG失败结果、旧PEL及新session登录；只有新鲜查询能力就绪才继续新的持仓/资金采集。候选不投真实流，旧query不重发，结算/报撤另按既定实际准入执行。具体摘要与证据见[飞泰第20节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#20-旧查询恢复失败接收已接通)。下列r9/r8及第19节中的待补证明是历史状态。

## 11月24日r9：修复只读查询触发全量重扫

已核验`reference/oc_ctp_feitai_r8_full_20261124/`的14项摘要。OC真实证据确认r8启动已缩减3856条、回收48402432字节，运行中也继续缩减；先新入库后交付回收的调度是本轮修正对象，不再保留“未执行prepare/出口完全无效”的猜测。r9仍用既有协议和XADD交付终点，不增加Relay回执或扩容。

用户已部署r9，Relay实际新cceb会话登录并送出订单/成交各一查询。新增`oc_ctp_feitai_r9_query_20261124`的6项摘要、7条相邻审计及独立runtime_failed摘要通过；3条心跳/原命令/reply与Relay原文一致，命令/reply与PG一致。订单SDK3记录为timeout、27.437秒、无行/无末页/错误null，不能当完整空。14:13:20.315653 UTC首错明确为4096队列等待空位超时，不是SQLite FULL或登录失败；成交查询仍未回、PEL pending1。

**OC下一项直接修现有调度，不增加门禁或平台。** OC已定位`refreshDeferred`因无关只读命令改变`journal.recordRevision`而全量重扫历史pending：缩小失效范围，必要重扫有界分片，保留真正本地dispatch/身份变化时的复查，让回调摄取、查询poll和心跳持续运行。当前没有远端函数计时，不宣称57秒全部耗在该函数。复用已有离线测试覆盖本次历史量级、连续查询、身份变化及原文防重；固定修复后再安排现场，不能靠扩容、延长超时或清历史解决。

尚需补第二条成交命令`relay-feitai-r9-20261124-1795529570179078587`的原SDK关联及result/outbox/ACK。SDK4同步0本身没有API和父命令证明，不将其猜成成交查询结果；不重新查询、换ID或为反馈重启。仅索取缺失的相关审计，不重复索取已核验的订单查询与首错。

当前11712条DLQ已被Relay原文落库，已收不等于柜台历史已完整或业务关联完成，仍不向OC发送收件确认。具体两命令身份、57.276/46.741秒间隔及位点见[飞泰第18节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#18-r9现场只读查询与回调阻断)。不要求新大材料包、模拟柜台或恢复平台，修复现有查询/回调调度即可继续原联调。下节保留r8核对前的历史口径。

## 11月24日r8现场接续：先解决明确FULL

用户已启动r8。Relay实读174440新会话曾登录并可查询，13:18:14.458 UTC（北京时间21:18:14.458）首次报告`journal_sqlite_full`，随后持续精简关闭态心跳；未发送柜台命令。故障前主文件536498176/536870912字节、callbacks80618/100000，不能把FULL说成回调条数满额或Relay未确认交付。仍需OC的首错/原生码及回收记录定位，不以心跳推定物理磁盘已满。

**Relay已完成当前5520条DLQ原文收件、摘要对比及续读，不存在等待Relay确认这一待办。** 这些原文含旧采集会话，不是本轮新报撤。原文已收到不代表OC本地确认已落盘，也不授权将未确认原文或本地未知执行删除。

OC下一项只核对：启动prepare实际缩减及回收量；成功确认的记录是否在运行中及时转为凭证；剩余未确认正文数量/字节及首次失败语句。基于该证据修当前缺陷，不扩预算、不重新建设存储或恢复平台、不靠再登录消化回放。Relay保持独立TEST收件，恢复查询能力后继续既定四查询和日盘测试，无需新协议或大材料包。实际时间线、位点及双方边界见[飞泰第17节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#17-r8现场登录后sqlite-full与真实dlq收件)。下节“尚未部署”是此前准备状态。

## 11月24日r8已固定，进入联调准备

已收到原始心跳附件及`reference/RELAY_HANDOFF.md`：r8固定`48ab0e68`、包已生成，尚未部署。Relay已核验六条1515字节原body/摘要，补齐精简关闭态故障解析及隔离PG续读；不再列“待原始心跳/待固定版本”，不要求OC补计数、做新协议或重发大包。当前线上仍是陈旧r7会话，不能沿用其ready。

**当前可转交安排见[飞泰交接第16节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#16-r8原文复验与联合执行安排)**：用户安排原目录升级后先连续完成登录/心跳/DLQ验证；建议11-25 01:00 UTC（北京时间09:00）起，在Meridian新鲜DCE行情下连续做2/5/3/1/10/1及对应撤单。窗口内不逐笔审批、不重启凑次数；实际结算决定、旧接收位点和新会话绑定由Relay负责。生产主服务不切换，未知执行不重报，不自动清仓。

## 11月24日以华鑫经验收口，不另建CTP协议

**用户再次明确：借鉴华鑫已运行的OC链路，CTP只保留柜台适配差异，不建设第二套交易管理、历史存储或恢复平台。** 接命令、调用SDK、发布原回报、发布确认后ACK、执行未知不自动重报，继续沿用现有Stream及单一body。标准化不了就送既有DLQ；长期原文、业务关联、账本和风险归Relay。无新增下游确认、审批、业务错误枚举或专用恢复协议，不反向修改华鑫生产链路。

收到OC基于`c916d971`的未提交增量说明：XADD确认持久后、无本地未决执行关联的外部原文缩减为投递凭证；未确认原文保留，待发DLQ正文有界补充；存储首错及独立故障心跳补齐。**方向接受，属于修正已交付正文仍积压的缺陷，不是继续扩建存储平台。** OC报告12个定向CTest及2个非PIE sanitizer入口通过；Relay未收到本轮`blocked-heartbeats.json`及清单，未独立复验其工作树、升级或回收量，也不能据合成FULL认定远端心跳停更根因。

当前安排只保留以下工作：

1. **OC固定修复版本。** 提交现有修正并给故障心跳原body/已有摘要；复用现有宿主机安装方式，不重做大材料包。明确新`delivery_receipt`状态不兼容旧r7，不能只覆盖旧二进制降级；未确认正文、执行未知、必要身份和结算状态必须保留。不再提高预算，也不将共享Redis客户端整体替换作为本次复测前置。
2. **Relay兼容与接收。** 原有解析器已允许缺失resource_usage；本轮补回调计数未知，仅接受明确execution、recovery_blocked、非空故障原因、recovery_clear=false且查询/报撤全false的诊断。原文不改写，展示不补零，不生成对账完成或执行许可。正常心跳及现有身份/镜像校验不放宽。这是Relay合成回归，尚待OC原body核验、尚未部署；没有新wire字段。
3. **下一次现场验证。** 用户安排正常停旧、备份、原目录升级后，核对同一路由/epoch的新会话、稳定心跳及真实DLQ发布。已确认发布不因Relay离线再投，未知发布只复用原message_id/body；若再次停更，直接查该会话首个原生错误，不猜测。随后在明确授权下做既定DCE查询和报撤场景，不以协议重签、旧历史全量关联或扩容作为前置。

华鑫组件应按实际适用点复用：不能机械复制证券字段清洗丢失CTP的NUL、前导零或原始错误，也不能把Redis重投变成SDK报撤重试。复用代码是减少维护成本，不要求先推倒现有CTP链路重写。当前增量未发布/未部署，生产环境和388已恢复状态不变，本轮不启动OC、不确认结算、不发柜台命令。

## 11月24日晚间r7新会话核验

新会话`ctpproc-b93d55577d42f3375d0bda89650d1aa7`与下节早间d11a及r6失败分开：本轮123条心跳无recovery_blocked、已报告broker_ready=true，结算/报撤关闭；3856条DLQ真实到Redis，原文编码/内层摘要及观测身份校验通过。交付边界不变，不要求OC等待Relay落库，本轮也未推进PG位点或发布任何柜台命令。

当前需查的是心跳停更：最新hb-123为11:36:35.900 UTC，11:57复查已陈旧约21分钟。末条主文件预算剩671744字节、warning=true/exhausted=false，不单凭此认定根因。请OC只读核对进程存活和该时刻之后首条本地错误/发布记录，不重启、不再次确认结算、不清状态、不重新打材料包。此前旧会话失败不作为r7新会话结果，完整证据及边界见[第15节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#15-11月24日晚间新会话与真实dlq只读核验)。

## 11月24日r7现场未通过

用户确认已部署r7，Relay实读新会话`ctpproc-d11a37205b4ace3d9d24760d724b864b`，07:38:31转为`recovery_blocked / assessment_broker_session_failed`；callbacks36977/100000未满、blocking4097，输入命令0。run_id/epoch未变；90秒DLQ等待新增0、07:41复查流仍不存在，不能把仅本地保留当在线交付。

Relay按旧位点补收14009条心跳，新会话37条与Redis原文/摘要完全一致；最大消息时刻间隔27.409秒，但不据此推断SDK根因。**OC下一项是本会话首次驱动失败审计和运行程序SHA256核对，不再是打包或新协议回签。** 保留原状态，不反复登录、不清pending、不重复结算、不继续扩容；已XADD确认的其他消息仍无需Relay回执。生产保持不变，现场结果及必要证据见[交接第14节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#14-11月24日r7启动现场核对)。

## 11月24日固定交付复验通过

本机已收到`oc_ctp_dlq_delivery_20261123`及`oc_ctp_handshake_dlq_release_20261123`，两份清单各13项摘要通过；固定源码为`872187121517d32866b02b99e63705f82da671e2`。**握手/回放调度及无父命令回调DLQ发送已交付，不再列为尚未开发。** 原3935字节候选不变，XADD确认即结束投递、无Relay回执的职责不变。

Relay使用两套脱敏输出独立完成8场景/12条原文的隔离Redis/PG收件、续读及业务隔离回归。不把对方测试日志当Relay重跑OC源码，也不把离线通过当真实握手恢复。固定材料注明`host_package_generated=false / deployed=false`，最后用户报告的远端r6仍为6ed385e；本轮未操作宿主机。

**OC下一项只需用该固定版本生成宿主机替换包，交由用户安排原目录替换，并回传实际部署提交及新会话状态。** 保留config/state/flow/epoch/结算记录，不初始化新路由、不重新确认结算，不新增接口或大材料包。Relay另行衔接独立TEST的DLQ接收并核对真实key/entry/body/SHA；原文分类和积压消化继续归Relay，不反向要求OC等待落库。具体结果及下一窗口顺序见[交接第13节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#13-11月24日固定交付独立复验)。

## 11月23日原文出口已对齐

收到OC握手/回放调度修正说明及单条脱敏DLQ候选。**接受既有`:dlq`、单一`body`、`message_type=deadletter`、`action=adapter.data_quality`，不新增收件回执。** 候选3935字节及完整摘要、内部1863字节摘要、观测身份、32个命名成员hex宽度和未知关联null均已由Relay离线复验；这是脱敏样例，不是实际柜台新输出。

Relay已接现有收件程序的独立DLQ原文捕获/续读：原字节、来源和owner/cursor同事务保存，不投影订单/成交/查询、不提升就绪、不写Redis或ACK OC。仅源码及隔离测试，未部署。OC继续完成**无父命令回调的持久DLQ发送**，不得为使用journal虚构command_key；本地deferred仍不等于已交付。

OC调度修正按其报告登记为离线实现、未部署，不能沿用旧r6心跳宣称恢复。下一步只需固定修复提交、接原文发布、保留同一状态并另约在线验证；不重复原则回签、扩容或重交整套材料。完整候选核验、Relay能力边界及双方下一项见[统一交接第12节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#12-握手修正与dlq原文接线)。生产与既有权限不变，无新增柜台操作。

## 11月23日以Redis写入确认为交付边界

**按用户最新决定：OC收到目标Redis Stream的`XADD`成功响应及entry ID，即完成该消息的投递责任；不再等待Relay落库、业务处理或收件回执。** 此项替代此前“由Relay提供最小持久收件确认后OC才能释放正文”的要求，该确认接口从双方待办中取消，不再新增一层交接协议。

- **OC负责柜台到Redis。** 保留未确认发布的原文、最小命令防重/执行结果、必要原生身份和结算执行记录。仅调用发送、超时或断连无确认不算交付成功；发布结果未知时沿原规则恢复同一message_id/body，不重新执行SDK报撤。成功发布记录持久保存后，正文可按本机保留规则释放，不以Relay消费进度或外部业务关联作为条件。
- **Relay负责Redis之后。** Relay及Redis运维承担Stream保留、持久化、容量/故障监控、续收、去重、落库和长期保存。Relay离线或业务处理失败，不要求OC重新投递已确认发布的历史消息。Redis成功响应不等于PG已落库，也不承诺零丢失；Redis故障或误删后的缺口由Relay/运维核对，不转成OC长期历史库职责。
- **必要语义不变。** 命令`XACK`不能代替结果`XADD`；发布成功不等于订单成交/撤成。无法标准化的回报也须真实发送原文和异常信息，不能把仅在OC本地deferred留证当成已投递。原文出口缺项单列，不要求OC先完成经济关联。

本轮只修改分工及待办，不改wire，不引入下游确认或额外Redis同步确认要求；未执行状态删除、清理器开发、部署、环境切换或柜台操作。飞泰当前仍优先解决[握手超时与回放调度](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#11-r6存储交付复验与现场接续)，不以扩大存储或建设历史平台代替修复。

## 11月22日飞泰DCE测试安排

**11-23 18:33当前接续：** 飞泰已产生真实心跳，但OC锁存`callback_action_request_mismatch / recovery_blocked`，查询/报撤均关闭；Relay无本轮命令。独立TEST reply/event收件worker已启动等待，450条心跳已持久保存并与Redis逐条核验。请OC直接核对首次异常原始回调/请求关联，保留现有state/epoch，勿再初始化空路由或重复材料回签；具体身份、证据及双方下一项见[现场接续](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#9-11月23日真实心跳及独立收件)。生产服务/权限及东吴旧状态不变，持续心跳不是交易就绪。

11-23 18:08更新：云TEST Redis升级已复查通过，现为7.0.15、AOF/everysec、noeviction，原配置问题解除。请OC按[同一交接第8节Redis安排](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#redis与接收器)准备私有连接参数及新run_id，双方完成独立接收准备和启动前复核后再协调初始化；不需要改wire、做新的兼容平台或重发材料。本轮未启动OC或修改生产。

OC `2fa9f34`脱敏材料4/4摘要及7组合成场景已经Relay独立复验，原文解析、隔离PG正逆序和查询/事件去重通过；没有需OC修改的协议兼容项，不代表真实柜台通过。Relay已接显式市场策略的TEST账户配置化，未部署。最新Redis、接收器、按日结算边界和OC下一项见[统一交接第8节](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md#8-oc接线交付后的安排)。不要将包内占位Redis、候选epoch或离线矩阵视为宿主机就绪。下一步是补云宿主机可达TEST配置/准备联调，不重复发材料或扩OC职责。

用户明确CFFEX官方环境在等待期货公司审批，新增飞泰原生BrokerID1022的DCE程序化测试。**本轮交接见[飞泰DCE测试准备及分工](OC_RELAY_FEITAI_DCE_TEST_PREPARATION_20261122.md)**；11-21每日启停与生产职责仍有效，DCE不替代三个完整CFFEX日盘。

行情补充：Relay直接复用Meridian目录/快照/SSE，不让OC补行情源。11-22已只读核对DCE目录250行；Meridian报告受管订阅已部署，但真实tick/SSE待11-23交易日验收，当前周末503不能标通过。优先完成显式TEST账户和日盘接线，不把手工限价入口或DCE分钟/日线作为前置；OC照常推进真实柜台转发。该状态更新替代下文11-20历史记录中的“目录待发布”，不改写历史验证结果。

指定生产版CTP API不等于Relay生产环境，继续TEST隔离。该柜台无行情、全天可测试，数量规则只作为测试预期，不在OC/Relay业务代码中模拟回报。OC复用配置化主程序，先核对SDK/网络/选定账户/合约及认证结算实际要求；Relay先补执行身份配置并复用Meridian日盘价格，再走原链路报撤/部成/异常后继续；非交易时段测试按需单列。旧东吴状态/持仓和生产链路不变，本轮没有部署、登录或发单。

## 11月21日每日启停与双方进度

**当前转交口径以[每日启停协调回执](OC_RELAY_DAILY_LIFECYCLE_COORDINATION_20261121.md)为准，无需再回签原则。** 接受盘前cron启动、日盘常驻、盘后SIGTERM、次日新进程；同一进程始终不断线跨TradingDay移出本期上线前置，已有实现保留。固定状态/来源/epoch、防重、未决责任和原位点仍延续；验收至少三个完整CFFEX日盘，允许每日正常启停，不加夜盘。

OC `053ded1`的普通执行减法、Redis/柜台重连及按需持久读取按对方报告登记为离线实现，未在Relay复验或部署；不能继续把这些工作笼统写成“尚未开发”，也不能写成生产验收完成。OC下一步收口同一程序生产入口、必要累计容量及自己的start/stop/cron和固定发布物，不建设历史平台。

Relay本轮实际核对仍在生产、API/worker正常、两户交易权限不变，本机CTP接收暂停。源码仍有TEST账户限定、固定session收件、本地五秒发布时限及缺少期货计划停机分类；000059至63的源码迁移进度不得推断为线上已部署。本轮没有新迁移或业务变更。

Relay下一主项为运输位点与每日业务会话分离、盘中换代/次日事实重取和旧输出归属，再接计划停机/日终采集、队列有效期与统一风险。下文日账本分页/容量/长期保留继续作为存储分项，不阻塞OC普通转发开发。首发单笔B/S、O/C和撤单，批量/CT/CY扩展不作为默认前置；真实CFFEX环境、生产资金、负载及启停时间待按回执落实。当前回执包含各项负责人、完成条件与最小交付，不要求重复大材料包。

## 11月21日日账本按实体存取

接续000062，新增000063及投影版本2。**只改Relay账本内部，不新增OC协议、查询、门禁或存储职责。** 本轮未部署、迁移业务库、切换环境或操作柜台；生产原权限、CTP测试暂停不变。

- 复用订单/成交表，增加原生委托索引、逐行摘要及成交可关联状态；别名所有者、歧义和数量累计单独按键保存。单次写入先读取输入ID的已有别名，再加载新旧别名对应的完整委托组，保持稀疏委托补SysID、身份冲突、超量和成交先到的原规则。正常路径不读取无关组或全日原文。
- 小型日汇总保存全局pending、冲突及成交身份版本；检查点绑定原文计数/字节、汇总摘要和事实数量。原文、事实、关联索引、日汇总与业务应用仍在同一事务提交，失败全部回滚。逐行摘要和原有dirty触发器涵盖新索引，不以跳过坏行获得成功。
- 完整`TradeStore.Read`在只读可重复读事务组装原有`TradeReport`；平仓基线写事务持有scope共享锁后读取，避免跨语句混合版本。收件质量/本地投影检查读取汇总，不重建完整报告。`Verify`继续用全日原文独立对照事实、私有索引及计数，金额不经浮点转换。
- 旧版本0/1日账本首次写入，先全量核对原文、旧报告、检查点与事实表，再一次性生成新索引。缺失/损坏或半转换状态拒绝，不静默修复。原始观察ID、字节、费用证据和交易状态不变。
- 部署须统一升级相关读写程序并先迁移63；新格式激活后，旧整日报告列置空，旧程序摘要检查失败，不能误读小型汇总为“无订单/成交”。新版仍能读取尚未激活的旧日。降级迁移拒绝任何已激活版本2或dirty日，不通过丢弃新索引/回滚旧二进制解决；产品化降级重建工具本轮未提供。

边界：同一委托组有大量成交/费用观察时仍按组读取，缺SysID的稀疏订单仍在空别名组；冲突原因列表保留在日汇总，完整查询/全量核验仍随当日事实增长。日内scope写锁及50,000条/64MiB保护不变，不宣称所有操作常数成本或已解除容量限制。下一项为完整查询的分页/范围读取、日容量资源保护和长期保留，不增加OC历史平台。验证见[测试索引](../tests/README.md#期货日账本按实体存取)。

## 11月21日日账本增量第一步

接续存储巡检后的日账本改造。本轮属于Relay内部实现，**不要求OC新增协议、容量平台、审计导出或交易前置条件**；生产环境/原权限和CTP测试暂停不变，未部署、迁移业务库或发送柜台命令。

- 新增000062：每个账户路由/交易日保存投影索引检查点，包含原生委托别名、歧义、成交可关联状态及数量累计，并绑定整日报告SHA256、原文条数/字节。检查点与原文插入、受影响事实行、报告和应用标记处于同一事务，不引入进程内权威缓存或额外SDK调用。
- 正常追加只按本次source_id读取必要历史以判重复/冲突，使用原有复合索引，不再解码/重放所有历史原文。复用原订单生命周期、成交v1/v2隔离、费用证据、超量和关联规则；只写受影响订单与成交，原生别名冲突会同时撤销相关关联。完全相同原文重投不新增事实或重写事实行，仍核对当前质量。
- 旧日保持原文/ID/费用观察不变。首次新写入先校验全量原文摘要、计数、source冲突和原报告，再激活检查点；失败整笔回滚。已激活后缺失/损坏/错范围或计数不匹配拒绝，不悄悄当成首次创建再重建。
- 语句级数据库触发器标记原文、订单/成交投影的新增/修改/删除/TRUNCATE；正常writer只在完整事务末尾清除dirty。意外修改不会因热路径取消全量扫描而被忽略，读取/收件质量检查也拒绝dirty账本。此机制不宣称抵御数据库管理员禁用触发器及同时改写所有证据；原文独立核验仍保留。
- 新增只读`TradeStore.Verify(ctx, scope)`，在可重复读事务按原始观察ID重建，比较整日报告、私有索引、订单/成交事实，不修账、不清dirty、不交接/重发命令。金额和数量不经浮点转换；应用查询后续失效及事件未完成仍叠加原质量标记。当前为内部核验接口，未新增公开HTTP动作或定时任务。
- 升级须停止相关writer并先迁移000062，不与旧writer混跑。降级保留原报告和全部原文，检查dirty/摘要/实际原文计数，不删除证据迁就旧版；旧版恢复全量重放路径。未部署前不能将本轮效果当线上优化完成。

**当时剩余项：** 整日报告及检查点索引仍整体反序列化/保存。上方000063已接续正常写入的实体存取与汇总读取；同一订单组、完整查询与费用观察的成本仍保留，50,000条/64MiB日容量不变，不宣称常数成本、无限容量或无人值守生产就绪。

复现及验证结果见[测试索引](../tests/README.md#期货日账本增量检查点)。核心源码、迁移和文档本地提交，不含私有材料、配置或运行输出。

## 11月21日Relay只读存储巡检

接续收件/命令积压改造，在现有`relay-ctp-worker`增加`--storage-check`。**无需OC新增协议、程序或材料；不把Relay历史存储工作转交OC。** 本轮没有启动业务巡检、部署、迁移、切环境或操作柜台。

显式使用已核验的TEST capture配置及该工具专属Redis/PG环境变量，不读取active-config。与`--run`、`--check-config`互斥；默认仍是离线检查。以下为用法示意，不是已执行命令：

```bash
relay-ctp-worker --config /absolute/private/capture.json --storage-check
# 可选：只填写操作者确认的本机挂载点，不填写网络挂载或假定的远端数据库目录。
relay-ctp-worker --config /absolute/private/capture.json --storage-check \
  --storage-path /explicit/local/data/mount
```

- 专属连接变量仍为`RELAY_CTP_CAPTURE_REDIS_URL`和`RELAY_CTP_CAPTURE_DATABASE_URL`，不在命令参数/报告输出凭据。核对TEST数据库名、配置来源指纹和Redis实际run_id；不建立或接管receiver，不修改owner/cursor/ACK、业务数据、Redis键或设置，也不登记/发布命令。
- 输出JSON含采样起止、明确配置的交易日及各项`ok/warning/critical/unknown/not_observed`。退出0只表示报告成功输出，不等于所有项正常；调用方须读取状态。采集失败/缺schema为unknown，不补零；未建立的接收器/日账本为not_observed，不伪称空数据完整。跨Redis/PG/文件系统不是原子快照，也不是命令准入证明。
- Redis INFO采集有3秒上下文限制，核对run_id后显示服务器级used_memory/maxmemory、RSS、淘汰策略、AOF最后写入状态、累计淘汰/过期次数。内存占比为运维参考，不冒充Redis排除复制/AOF缓冲后的精确淘汰计算；maxmemory=0表示未设上限，不代表无限物理余量。历史evicted_keys>0保留warning并明确是累计值，不宣称当前仍在淘汰；AOF正常不等于持久性验收。
- PostgreSQL只读可重复读事务有5秒上下文、单语句1.5秒限制。显示数据库及选定账表/索引总体积，**不是磁盘可用空间**。按现有事务计数读取reply/event的pending+quarantined及保留历史，不扫全部原文；命令只扫部分索引前4097条，超过4096时明确标lower_bound。日账本只读取配置交易日，不用最新/历史其他日期替代，不证明正文完整性。
- 容量使用率达到80%预警、90%严重，满额保护沿用现有写入路径；告警本身不改变授权、自动清理或重发。`--storage-path`最多8个显式本机路径，以Statfs的可用块和inode报告余量，20%/10%对应预警/严重；失败、溢出、未知inode不补零。文件系统调用依赖本地内核响应，不宣称可超时取消网络挂载。报告中的本机路径和远程Redis/PG存储始终分开，远端物理余量标unknown，须之后对接实际宿主机指标。

**本轮完成的是可执行只读巡检，不是已上线的持续监控/告警通道。** 未加定时任务或常驻服务，不把慢统计放进收件热路径；完整磁盘耗尽、通知接入和生产持续负载尚未验收。

日账本的下一项已定位：`TradeStore`当前每次写入读取并重放同scope全日原文，仍有50,000条/64MiB限制。先将正常投影改为有界增量并保留独立全量核验/重建，覆盖重复、逆序、冲突、成交先到与事务回滚，再处理日容量；不能只去掉上限造成每单成本随历史持续增长。长期保留仍待；原最小持久交接确认待办已按11-23决定取消，不要求OC新增恢复平台。

验证范围与复现见[测试索引](../tests/README.md#期货只读存储巡检)。本轮核心源码和文档本地提交，不包含私有配置、原始材料或运行输出。

## 11月21日Relay命令结果积压

接续上一轮收件容量改造，移除Relay自身按路由累计4096条/64MiB审计记录即停止登记的终身额度。**不新增OC动作、权限、清理要求或材料包**，仍使用现有命令登记、发布结果、查询及回执处理。

- `000061`保留全部历史命令、别名、原文、审计与防重预留，将历史审计计数扩为BIGINT。每个有效原始意图有一条结果等待记录，最多4096笔/64MiB待收结果；字节按原命令、意图及已保存登记证据计算，不重复计每次审计。部分索引只扫描未完成项，不扫描所有历史正文。
- 新意图额度不足整笔回滚，API返回503及积压原因，不留下可发送的半条登记。重复原请求、合法别名、明确拒绝及冲突仍可核对留档，不因在途满额失去防重能力。数据库不可写时仍失败，不以取消历史上限代替存储保护。
- 当前绑定下完整、验证通过的`ready/failed/accepted`结果与原文交接、容量释放同事务；明确原子发布门禁拒绝的`not_published`也同事务释放。仅`attempted/published`、缺页、失效查询、未登记发布、冲突或未知执行均不释放。晚到矛盾重新计入待核对，即使超过接单额度也保留事实；新的接单继续受限。
- **释放的是结果等待容量，不是订单终态或资金/持仓风险。** `accepted`不等于成交，命令失败不替代撤成；平仓预留、交易权限、持仓和原命令禁止重发规则不变。不会通过删除历史重新获得SDK发送资格。
- 升级对旧命令先保守标为待核对；现有reply worker分批复核原命令、发布绑定、完整回执原文/摘要和重新组装的结果，独立查询使用原查询验证路径。未知项继续保留，轮转扫描不因头部未知而饿死后面的已完成结果；不借用当前session改写历史，不补发柜台查询。
- 迁移先核对实际审计数量/字节；不一致拒绝。降级先核对记录与等待元数据，历史超过旧上限则拒绝降级，不裁剪记录。发布需停止相关writer，完成000061后启动新版；本轮没有迁移业务库、重启服务、切环境或报撤。

真实磁盘监控/耗尽、下游日账本容量和长期保留仍待；原最小持久交接确认待办已按11-23决定取消，不宣称无限常驻或生产验收完成。合成数据及临时PG/本地Redis验证见[测试索引](../tests/README.md#期货命令历史与结果积压)。下文同日及11-20的“route注册待续”是此前阶段记录，以本节为准。

全量Go、vet和接收程序构建通过；容量压力、并发、回滚及历史核验均已隔离复测。测试夹具表名/缺迁移问题修正后专项race通过，详细范围与未运行线上项见测试索引。核心源码、迁移和文档本地提交，不包含私有证据或运行输出。

## 11月21日Relay积压暂停与续读

已接续下节的worker缺项，不新增OC协议、查询动作或清理要求：

- 收件达到未处理额度后返回`backpressured`，停止新XREAD，但继续按既有绑定处理已收到的回执与本地订单/成交事件。只保留未提交页的容量需求，不在内存缓存正文替代Redis；容量不足时有界退避，原位点不动。未关联或隔离原文仍占积压，不伪标已交接。
- 待处理容量足够后，在同一owner下核验run_id/epoch/命令组、Redis可观测历史及PG原文位点，再读取并原子提交。仅容量不足可继续等待；来源变化、丢失/篡改、位点或计数错误、投影/写入故障仍停止并关闭健康状态，不自动恢复未知执行。
- 迁移`000060`保存reply/event各自的暂停状态。先关闭收件健康，再处理积压；另一通道正常不能覆盖。只处理成功而未成功续读时仍不可用，不因持续日志或OC新鲜心跳误判可发命令。重新健康也只是恢复原收件条件，不新增账户或交易授权。
- 明确停止/取消后保留owner/cursor、未处理和隔离原文，可由原有显式接管机制继续；不自动重启、重建epoch、ACK OC或重发任何交易。降级前必须停止worker，不用降级消除暂停诊断。

部署仍须停止相关writer、完成000059/000060迁移再使用新版；本轮未操作业务库或当前进程。真实磁盘预警/耗尽、route命令注册4096条/64MiB限制、下游日账本及长期保留仍待，不宣称无限常驻或生产稳定性验收。仅留档心跳/无可处理绑定的原文也不自动释放。

隔离回归以实际64MiB合成原文验证暂停、回执/本地事件真实交接后续读、暂停不重复XREAD、另一通道不能覆盖健康、取消/重开及消息丢失/来源变化/事务故障；不接业务Redis/OC，不执行报撤。验证入口见[测试索引](../tests/README.md#期货收件历史与积压)。

本轮全量Go、vet及CTP接收程序构建通过；临时PG/本地Redis扩大race回归190.000秒通过。需要共享Redis配置的旧用例跳过，不计线上验收。核心源码、迁移、回归及文档随本轮提交，不包含私有材料或运行输出。

## 11月20日Relay收件积压改造

按下节分工先修Relay自身限制：`StreamStore`原来的每物理流累计50,000条/64MiB额度，改为`pending + quarantined`未处理积压上限。已交接的`delivered`原文继续保留，不占处理额度；隔离不等于解决，不能通过隔离释放额度。原文、摘要、来源、接收ID、owner/cursor及业务关联不删除、不重置；交接下游仍不表示交易终态或经济结清。

- 迁移`000059`将历史总条数扩为BIGINT，移除历史总量上限；增加分状态条数/字节计数，通过数据库触发器与插入/交接同事务更新。常规`Status`及容量检查不再扫描全部历史正文；独立证据审查/业务质量核对保留原有完整检查，不将计数当内容正确证明。
- 单次页数/字节、原文摘要、来源/位点、旧owner拒绝及去重边界不放宽。积压满时返回独立`ErrStreamBacklog`，原页/位点不部分提交；原文读取、真实交接及相同原文重投核对仍可继续。数据库写入失败仍回滚，不把失败当接收成功。
- 迁移先核对历史实际条数/字节与旧计数；不一致拒绝，不偷偷修证据。降级到旧版前检查原文和计数，已超过旧上限则拒绝降级，不裁剪历史凑回滚条件。升级须先停止相关writer并完成迁移，再启动新版；不能只替换二进制跳过schema。
- 回归使用合成数据、临时PG及本地Redis。包含50,001条收件、超过64MiB历史、满额后真实查询交接、隔离不释放、原文重投/并发/重建读者、事务/计数故障回滚及迁移/降级防丢；不接共享Redis、真实OC或生产数据库。

最终全量Go、vet及临时PG/本地Redis专项race通过；曾发现删除同步扣计数会掩盖原文缺失，已修为仅新增/状态交接更新并保留反例复测。共享Redis专项未运行，不计线上验收；复现入口见[测试索引](../tests/README.md#期货收件历史与积压)。

**已完成源码接线，未部署或迁移业务库。** 本轮不新增OC动作、交接确认或自动清理；原文仍全部在Relay。route命令注册4096条/64MiB、下游日账本边界、真实磁盘预警/归档及积压自动处置仍待。当前worker遇满额仍安全停止并关闭健康许可，底层允许继续处理不等于已实现自动排空/续读；需后续显式接线，不能宣称无限常驻。仅留档的心跳若仍为pending，也不伪标delivered释放容量。生产、原权限及CTP测试暂停保持不变。

## 11月20日持久化职责重新收口

**OC是柜台协议适配与可靠转发程序，Relay是交易管理与长期账本系统。** 用户指出OC容量工作过重；此前Relay将“存储/身份按需访问、安全保留”整体排为OC主线，范围过宽。本节替代下文历史清单中此类笼统要求，不要求OC建设长期历史库、归档平台或业务恢复平台。已交付SQLite及导出保留复用，不推倒重做。

### 职责分工

| 事项 | OC负责 | Relay负责 |
| --- | --- | --- |
| 决策与准入 | 无损编码并执行明确命令；保留账户/路由、字段合法性和SDK可执行性检查，不改价、改量或自动重报 | 权限、交易时段、Meridian定价、数量/资金风险、开平分桶、是否确认结算；通用CTP协议不按交易所名称增加门禁 |
| 柜台事实 | 登录/连接状态、查询原始范围和完整性、订单/成交/错误真实回传、命令与原生身份关联 | 标准账本、外部订单经济关联、去重、资金持仓核对、清算、绩效及产品汇总 |
| 持久化 | 为防重执行、回包关联及投递至Redis保存最小工作状态，Redis写入确认即完成投递 | 承担Redis消息保留及Redis到Relay的可靠接收；长期保存原文、命令及全部状态演进，负责查询、修订、历史重建、归档、备份及长期容量 |
| 异常与恢复 | 明确区分未发送/已发送未知/明确结果；技术重连与SDK代次隔离；只重投原消息，不重做未知SDK操作 | 核对未决命令和业务事实，决定新的查询/报撤/结算动作，承接人工处置与历史修复 |

OC不需要判断一笔ETF或期货交易是否经济结清，也不应为了外部订单成本/资金关联等待Relay账本闭合。无法标准化的回报保留原文并报告原因，不丢行后声称完整成功；最小异常原文出口如有缺口由双方补齐，不能把本地日志存在说成Relay已收到。无关外部回放或普通拒单不退出全进程、不阻断无关本地报撤。

### OC只保留这些工作状态

1. 命令身份、原意图摘要、已执行/未执行/未知状态及原结果。SDK调用前留下必要标记；重投/重启不产生第二次SDK发送资格。
2. 当前及仍需关联的原生订单身份、OrderRef防冲突信息、会话/代次和回调关联。保存这些字段是为了准确转发，不是复建资金、持仓或订单经济账本。
3. 尚未取得Redis写入成功确认的回执、事件和必要原始回调，保留原消息身份/正文、发布结果与命令ACK进度。发布结果不明时可以按约定重投同一消息供Relay去重，不能重新报单或撤单；来源绑定不明时先停止对应发布。已确认发布的消息不再等待Relay收件确认。
4. 按账户/柜台TradingDay记录明确授权的结算确认执行结果。同日成功或未知不重复；次日是否确认仍由Relay决定。

不要求OC长期保留全部已交付查询页、重复回调副本或诊断日志供历史分析；不要求每次启动重扫所有历史业务并做经济对账。必要协议审计的保留期仍须按部署/合规要求执行，不能据本节擅自删除现有文件。

### 容量处理应保持简单

- 复用现有SQLite及少量索引，正常路径围绕当前命令、活动身份和未投递结果读写。不另换存储技术，不先做通用迁移、压缩分层、冷热归档或跨机器恢复框架。避免随历史增长每单全量复制/重写，是这层必要工程修正，不是新账本项目。
- 累计处理2,000笔命令/10,000条回调等历史计数不应成为常驻服务的终身业务额度。不能简单删掉保护或调大数字冒充解决；区分在途积压、已完成历史与日志，再按实际可用存储、写入失败和未交付积压做报警/背压。当前旧上限尚未据此修改或验收。
- 已获Redis写入确认并保存发布结果的大正文与日志可按明确规则轮转，不等待Relay收件或业务结清；小型去重标记、仍需使用的原生身份、成功/未知结算记录独立保留。不能因订单已终态、跨日、TTL到期或清掉旧记录就把旧命令当新命令执行。是否能缩减去重保留范围，须先证明旧消息在该范围外只会被拒绝而不会重新执行。
- 未知执行、未确认投递及仍用于本地执行/消息关联的必要证据不自动清理；已投递的外部原文不因Relay经济关联未完成而继续占OC待投递积压。磁盘确实写不下时关闭无法可靠执行的入口并报告；能安全继续的撤单、只读查询和诊断分别判断，不用“容量保护”强行退出一切，也不能在无法留执行记录时继续报撤。

### 交接不等于业务结清

按11-23用户决定，`XADD`成功确认即为OC消息交付边界；它不等于Relay已落库或业务已结清，但后两项不再属于OC投递完成条件。`SDK返回0`不等于订单终态，命令`XACK`也不能代替结果发布。Redis之后的保存、续收、缺口核对及业务关联归Relay/运维。

**取消此前Relay向OC提供持久收件确认的计划。** OC不查询PG、Relay位点或消费lag来判断投递完成，也不因Relay暂时离线重发已确认发布的历史消息；只处理其自身未确认/未知发布及命令防重责任。原文尚未真正发到Redis的缺项仍需补齐，不用本地日志替代发送。

本轮不开发清理器、不删现有state，也不将“先完成自动归档/清理”设为下一轮报撤联调前置。先按实际使用量保证有人值守测试的空间和积压可观测；生产仍须验证OC未确认积压与Relay/Redis保留、故障背压和恢复，不把Redis成功响应当成零丢失保证或生产验收完成。

### 下一步直接执行

1. **OC：先闭合普通转发路径。** 继续删除重复业务门禁，准确回传查询/报撤/成交；普通失败后服务继续、撤单调度独立。已完成项不重复开发；不为本次边界澄清新增大材料包。
2. **OC：只修必要运行可靠性。** 沿用SQLite做最小工作状态读写，明确目前实际容量触发点；技术断连有界恢复、代次隔离、原消息补投和TradingDay切换按现有实现补验，未知报撤不自动重发。不以完善全历史存储/迁移平台作为这些功能的前置。
3. **Relay：承担长期责任。** 继续常驻收件/账本容量与归档、Redis保留和来源连续性、跨会话业务关联及查询/报撤统一风险入口；不开发OC下游收件确认，不把Relay每流原文数量/大小限制转嫁给OC。当前这些容量与恢复缺口仍未完成。
4. **双方：按实际故障验收。** 验证重复命令仅执行一次、未发布结果可恢复、明确拒绝后继续、收件中断保留积压、真实磁盘/事务失败不错误ACK；无需新增OC经济账本。联调仍需明确窗口，当前仅日盘，不增夜盘任务。

本轮仅修订职责及优先级，未改协议/源码、存储格式、清理规则或线上配置；不删除/迁移状态，不切环境、重启OC、查询柜台、确认结算或报撤。下文历史实现与测试结果保留，不视为上述待办已经完成。

## 11月20日交易所中立接线

用户新增边界：Meridian增加DCE，CTP适配应通用，不把首轮SHFE测评或CFFEX策略范围固化为协议白名单。仍不做夜盘，不改成全账户全市场自动放行。

### Relay本轮

- 通用报单/批量命令、独立约束查询、订单/成交解析不按交易所名称限制；ExchangeID保留长度/字符编码校验。v1/v2编码字节不变，v2九段已有交易所，不新增身份版本、不改历史ID、不双算成交。
- Meridian精确标准ID与原生InstrumentID映射为依据，大小写、前导零和后缀不改写。例如`L2612F.DCE`映射`l2612F`，不能剥离F或据代码推导CTP ProductID。目录仍需唯一、正式覆盖、普通期货、active、tick/乘数和版本；当前行情仍需同交易日、可用和新鲜。不从目录上线推导实时行情已就绪。
- 账户执行服务新增可选`markets`配置，取代新配置中的`cffex`专项策略；新市场无需再改程序白名单。开仓B/S及手数上限由Relay控制；普通C仅在显式`combined`模型且当前完整持仓满足单方向合并行契约时允许。平今/平昨的分桶预留尚未实现，明确拒绝，不能伪称各交易所所有开平已完成。
- 委托价格以Meridian为来源，保持请求原价和原数量；本轮没有把测评柜台独立报价推广至实盘，也不新增OC隐式行情查询。
- 撤单不依赖新单行情、数量上限或是否允许新增平仓；仍需要该市场日盘配置、独立撤单授权、当前源/会话及真实可撤证据。移除整个市场配置将关闭该市场报撤，因此有活动单时仅关闭`submit_enabled`，保留撤单市场配置。
- 终端新增DCE，后续市场选项来自目录；不把CFFEX、DCE等不同市场的权限/时段汇总为可通用复用的许可。旧SHFE测评/CFFEX配置作为历史兼容路径保留，不自动切新策略。当前HTTP服务仍为既有东吴TEST范围，不借此解除生产账户与环境保护。

### OC直接推进

1. 普通CTP入口不再依ExchangeID硬编码拒绝DCE/CZCE/INE/GFEX等；共享SDK的请求/回报编码沿原协议，原始InstrumentID、ExchangeID、开平及投保不重写。现有无法编码的业务类型明确失败，不把未知值默认成SHFE或开仓。
2. 继续原独立事实查询，准确回传目标合约约束、持仓日期桶、冻结、柜台错误与完整性；不增加第二套行情准入、交易时段、额度或账户授权。账户实际交易权限仍由柜台响应证明。
3. 查询与实时成交统一现有v2九段身份，保持交易所隔离；实际回包的差异交Relay处理。不得丢弃不能转换的行后宣称全量成功，不因普通拒单退出。
4. 不必另起一轮原则回签、迁移或交换二进制。交付时说明普通路径残留的名称限制是否已移除，以及仍不能标准化的具体字段；运行可靠性按顶部持久化分工推进，不再泛化要求OC建设历史容量平台。

### Meridian与验收

Relay核对的本地`大商所期货全交易所能力接入.md`记载250个DCE期货及目录/日参数核验，仍标记`production_catalog_promoted=false`、实时订阅待验收。用户所述能力进展与该文件可能存在更新时间差；本轮未查询线上行情，不能据此否定已部署能力，也不能提升本地验收状态。下一次获授权测试前由Relay直接核对最新发布目录和新鲜行情，不要求OC与Meridian互相对接。

后续依次补分桶平仓模型、节假日日历与生产资金/保证金、跨会话活动责任承接，以及多市场真实TEST样本。现有保证金/账户权限缺口未被本轮消除，不能声称已可生产。所有回归样本均为合成数据和隔离数据库/浏览器，不是DCE或其他柜台在线成交证明。

本轮验证：`go test ./...`、`go vet ./...`通过；临时Unix socket PG下69项交易所/开平/撤单/服务回归通过`-race`；CTP Python契约113项、终端Node回归45项通过。DCE/SHFE预检桌面1600与手机390视口通过；600条K线、SSE及证券/期货切换回归通过。旧浏览器脚本依赖真实账户列表的隐式前提已改为全API合成拦截，不访问业务数据。浏览器证据位于`outputs/recovery/futures-multimarket-20261120/`，不纳入Git；无上线、切环境、修改账户权限或柜台操作。

## 11月19日生产化下一轮工作

### CFFEX普通开平仓服务接线

11-19接续：现有`TestOrderService`及HTTP报撤服务新增操作员显式`execution.cffex`配置，默认不启用；未迁移业务库、部署、改权限或执行柜台操作。仍限既有东吴TEST身份及独立测试库，不是生产期货准入完成。

- 支持正式Meridian目录中的IF/IH/IC/IM真实合约，B/S、普通O/C、投机、多手及配置的每单手数上限。不扩国债、期权、CT/CY或夜盘，不把合成IF2701测试参数当实际可交易事实。SHFE旧测评边界不变；客户端不能传策略开关、可平量、持仓查询ID、行情来源或会话覆盖。
- CFFEX使用09:30–11:30、13:00–15:00连续日盘，周末关闭；与原SHFE测评时段分离，尤其10:15/13:00不误用SHFE休市规则。依据中金所[IF交易细则](https://www.cffex.com.cn/u/cms/www/202003/27165436e0mo.pdf)、[IM合约](https://www.cffex.com.cn/u/cms/www/202207/18190308vxpv.pdf)。这只是时段检查，不代替节假日日历、实际柜台TradingDay和新鲜可执行状态；完整日历接入仍待。
- 服务从Meridian获取正式映射、tick及实时快照，保存委托原价，不采用测评柜台报价或自动调整价格/数量。Relay本地授权有明确账户和期限，报单/撤单独立；每单手数上限不是保证金或组合风险校验。
- 平仓登记在一个事务中选取当前绑定下最新已尝试的持仓查询并预留数量。最新查询失败、缺页、未知或缺失均拒绝，不挑旧成功值；已有桶换快照须走上节所述显式核对。发送尝试事务再次检查收件健康、预留与最新事实，原文/持仓/成交冲突不能绕过。新请求失败回滚命令与数量；已登记的未知发布保留责任，不自动重报或放量。
- 撤单累计多笔唯一成交，重复成交不重复扣量，矛盾或最新未覆盖成交拒绝发送；完全成交不再当可撤。取消报单品种/手数策略或关闭报单后，同会话原本地单仍可走独立撤单授权，不需要行情。每原单一次撤单尝试的原保护暂保留，明确拒撤后的下一尝试待实现。
- 终端只读权限视图新增`execution.cffex`分品种上限/日盘状态；旧顶层布尔保持SHFE语义，不能直接用旧按钮启用CFFEX。**本轮未改前端控件或发布SDK wheel**。底层显式操作员CLI可校验CFFEX本地许可，但不会自动登记平仓预留，不作为已完成的统一CLI入口。

隔离测试覆盖四方向、默认关闭、策略复制隔离、客户端越权字段、日盘边界、多手原价、8手可用的并发预留、查询失败/未知不回退、发布未知不重发/释放、部分/重复/冲突成交与独立撤单。首轮持仓合成样例误将会话放进payload，被严格schema拒绝；修正样例字段位置后通过，未修改接收契约。真实CFFEX柜台、正常运行容量/恢复、生产资金/保证金、跨会话及活动快照衔接均未验收。下一项先接终端和统一入口及拒撤后新尝试，不再以本轮源码完成宣称可生产。

OC无需新增wire、数量预留或业务授权；按顶部职责收口继续最小工作状态、断连及TradingDay任务，原始完整性/身份/幂等及未知不重发保留，不需为Relay本次接线重交材料。

### 平仓原子预留与命令登记

11-19接续数量核算，Relay新增`CommandStore.RegisterCFFEXClose`及迁移`000051`，仅源码和隔离测试，未迁移业务库、部署或发送柜台指令。当前生产/权限及TEST暂停不变。

- 一个事务提交平仓命令、幂等/委托身份、数量预留和审计。先复用路由锁，再按环境/原生券商/投资者/交易日/合约/方向锁定数量桶；不同gateway不能为同一投资者重复领量。数据库任一步失败全部回滚，超量不留下可发送的半条登记。
- 重新核对PG原始持仓回复、完整分页、命令/发布关联及来源绑定；锁定本地收件与账本写入，未分发输入不静默漏掉。全部相关命令由持久登记选取，不再由调用方提供数量清单。初次绑定完整基线摘要、session/代次/TradingDay，此后不自动切换快照或gateway。
- 同消息重试、幂等别名和重建读者返回原预留，不再占量、不获得重发许可；没有预留的旧命令不能借重试补成新预留。原预留证据保留，不用删除记录表示释放。
- 后续计算据真实订单/成交扣量，累计与逐笔成交不重复计数。执行未知、只登记撤单或仅命令失败回执均不自动释放；撤成释放未成交部分，已成交仍扣量，基线柜台冻结不被本地终态释放。未纳入预留的平仓意图/外部事实、未关联成交、损坏证据或基线变更均拒绝新预留，等待覆盖核对。
- 隔离PG race验证：8手可用时12笔并发3手请求只有2笔登记；同单8并发只1份预留，跨gateway2并发只1份；部分成交撤成、重复/乱序、命令及预留写入故障回滚、原文损坏和降级拒删均覆盖。一次跨gateway测试夹具漏改routing被严格解析正确拒绝，修正合成输入后复跑通过，不改解析保护。

**本次接续：快照衔接与发送前数量复核（仅源码/隔离测试）。**

- 新增`RebaseCFFEXClose`：同路由/会话/代次/日，所有已登记平仓均有确定发布和真实终态；本地观察与发布完成均早于新持仓查询。新总持仓必须等于旧基准减去尚未吸收的成交，今/昨仓不异常增加，柜台冻结保持不变。不把冻结数量相同当成挂单覆盖证明，不支持活动订单期间的切换。
- 迁移000051（尚未部署）增加追加式基线证据：保存新旧查询关联、原文结果摘要和逐单已吸收量。再次刷新不重复扣已吸收成交，晚到矛盾仍阻断；旧预留字节和旧命令的幂等返回不变。基线指针与新证据同事务，失败全部回滚，旧基线不能倒退。
- 共用持久发布入口在新发送尝试入库的同一事务内核对CFFEX预留、当前基线、已收件未处理输入及订单/成交账本；未预留、已有执行事实、损坏或冲突均不发送。已有`attempted/published`优先解析原责任，结果未知不重发。查询结果更新但尚未核对时，不沿用旧快照登记或发送新平仓。
- 定向测试使用真实PG及合成运输：部分成交撤成后两轮快照、旧证据重读、竞争登记、事务故障、工作态/未发布/发布未知、查询交叠、冻结/数量不符、跨会话、迟到矛盾及发送前再次校验。测试专用调用绕过的只是旧SHFE测评策略，**公开API/CLI仍拒绝普通CFFEX发送**；不冒充现场报撤。

**接续/仍未完成：** 当前只支持TEST普通`C`投机数量，历史`Before.Available`与基线证据都不是交易许可。HTTP服务已由上节接续，普通`Register`仍仅登记意图，CLI不自动预留；未配置时仍为原SHFE测评范围。尚未支持活动/未发送预留跨快照承接、跨会话/跨日、外部交易覆盖、冻结变化及明确未发出后的预留释放；这些情况保留责任并拒绝继续，不靠删除记录恢复。新查询到达前已登记但未发送的预留也适用此边界，暂不能自动转移。本地事务不证明未收到的柜台事实，也不使非原子查询变成原子快照。现有命令/账本容量不扩大，CT-P0.2仍doing；OC无需新wire或持仓预留逻辑，继续约定的存储/连接/TradingDay工作。

### 平仓数量核算与长期挂单撤单增量

11-19后续Relay已实现`CalculateCFFEXCloseCapacity`，只做离线/只读核算，不是原子持仓预留或下单许可。生产环境不切换，新代码未部署，TEST收件仍按20:00切换安排停止；无柜台查询、报撤、结算确认、持仓处置或业务库迁移。

- 以同账户/路由/会话/连接代次/TradingDay的完整持仓结果为基准，区分多空、投机套保及投资单元；只核算CFFEX普通`C`平仓，`CT/CY`不默改、不提前宣称目标柜台支持。
- 当前剩余昨仓用`Position-TodayPosition`，不直接使用静态`YdPosition`。卖平多仓扣`ShortFrozen`，买平空仓扣`LongFrozen`；其他桶不互相借用数量，完整空查询与缺失/失败查询分别处理。字段含义参考[上期技术CTP开发指南4.4](https://www.eastmoneyfutures.com/software/9809db08-c8cb-4cc4-b631-8a16f0c2dfb9/0f757a06-10a5-48c2-817e-362b42202b51/a7a19350-141d-48c0-b586-253cb3ec5b18/CTPcdg_ch_2016-10-27.pdf)及[VeighNa CTP原始持仓映射](https://github.com/vnpy/vnpy_ctp/blob/main/vnpy_ctp/gateway/ctp_gateway.py)；这些资料不替代东吴目标账户在线范围验收。
- 计算只接收基准之后的明确平仓意图；未发布/执行未知仍占量，累计成交与逐笔成交取相互覆盖的证据，不相加；撤成仅释放剩余量，已平数量继续扣减。基准里的柜台冻结不会被后续本地撤单随意释放，重取快照需先对齐覆盖范围，不能把所有本地挂单再扣一次。
- 实际报撤服务不再因工作态回报超过一分钟而拒绝撤单；当前会话、来源、订单身份、未终态和持续收件健康仍检查。发布事务内也复核收件健康，客户端/CLI不能只借服务assessment名称跳过检查；旧测评CLI的原时效边界不改。
- 单元回归及隔离PG/Unix socket Redis验证包含部分成交撤成、累计/逐笔重叠、正逆序/重复、重建读者、数量溢出、跨scope/日/会话拒绝，以及旧挂单与陈旧/停止收件的区别。测试重建读者不是OC重启或真实断网验收。

**本阶段后续：** 同事务登记/预留已由上节接续，普通CFFEX发送及权限、快照覆盖切换仍待。当前纯函数不能独自保证并发请求不超平，也不处理未关联外部交易或快照期间的非原子变动；今昨仓拆分只展示基准，不作为CT/CY可平量。跨会话挂单、多手撤单回报聚合、明确拒撤后的新尝试和API/CLI统一入口仍待。CT-P0.2继续doing，不因数量试算完成而开放交易。

OC按顶部职责收口继续最小工作状态、Redis恢复、TradingDay工作，不需为本轮改wire或重复交材料。同日柜台重连`2d1c559/6183673`保持OC报告的离线实现状态；“排空旧回包”必须保留真实旧订单/成交，旧查询不能完成新请求。历史夜盘清单不作为本期待办。

### CFFEX双包复核与下一步

11-19收到`reference/ctp_cffex_facts_review_20261119/`与`reference/ctp_cffex_execution_review_20261119/`，原样归档到`testdata/oc_ctp_cffex_*_review_20261119/`。两包清单4/4、9/9通过。事实实现`0298c94`，执行实现`7503f11/bf9df17`、样例`d8482e8`；均为离线假SDK/I/O，未部署或连接柜台。**本轮接受CFFEX离线协议兼容与接收层增量，不是上线或真实交易验收。**

| 本轮核验 | 结果与边界 |
| --- | --- |
| 独立事实 | 原命令及原回复通过现有解析；静态/动态分别采样、`atomic_snapshot=false`、空买卖一保持null。样例IF2701的tick/乘数/限价/日期不是实际合约规则，不能写入Meridian目录或用来报单 |
| 普通执行 | 117次合成输入、215条原业务输出、21条选取原文的长度/SHA通过；六场景保留失败、部分查询、独立拒撤及成交先到语义。32处事件/查询成交v2由Relay独立重算通过；跨场景复用ID属于独立测试状态，不合成一个真实命令序列 |
| Relay兼容修正 | 命令语法/登记、显式事实查询及成交v2接收由SHFE扩至SHFE/CFFEX；不改九段算法或旧SHFE向量。O/C/CT/CY、B/S、价格/手数原值保留。实际发送、账户权限和原生测评定价的原有边界未放开，不以解析支持冒充CFFEX下单入口已完成 |
| 持久账本 | 隔离PG正序/逆序、重建读者、重复原文接收均通过：部分成交后撤单及成交先到两场景各8委托/8成交，无漏计/重复计、未关联或冲突；不是线上Redis/OC重启恢复验收 |
| OC减法证据 | 六场景隐式合约/限价查询及结算调用均0，原生买卖/开平不改写；已知持仓留在复核清单，不单凭正常退出码认定清仓。覆盖坏请求/拒绝后继续，但SDK调用次数为合成结果，不证明实盘行为 |

Relay本轮为源码、测试及文档更新，未部署新二进制、迁移业务库、切换环境、发查询/报撤或确认结算；今日CTP暂停、已有2手多仓及权限不变。全量Go/vet、112项Python契约及隔离PG定向race回归见[复现入口](../tests/README.md#cffex双包接收回归)。中间发现的旧SHFE专属反例及迁移回滚遗漏已修正，不称首跑全绿。

**OC可直接继续，无需重做字段矩阵或再交大包：**

1. 本轮事实包中“CFFEX普通执行未完成”的早期剩余项已由后续执行包接续，不重复开发；保留现有消息/意图/成交身份和真实失败。实际CFFEX仿真环境、目标合约及开平适用性仍须核实，不能从O/C/CT/CY编码通过推断柜台全部支持。
2. **11-20修订：** 此前“优先存储/身份按需访问和安全保留”的笼统要求由顶部职责收口替代。先普通转发、短断连安全恢复及TradingDay接续；只修影响可靠投递的最小状态和实际容量问题，包含`readonly_audit_limit_or_external_change`，不建设全历史平台。沿用既有SQLite/导出，不删未知责任、未知报撤不重发。交付版本、实际剩余项及相关测试即可。
3. 外部空SysID/无法转换行保留原文和失败，不删行称完整、不耦合无关本地报撤；BizType专项继续等待已约定的生产只读窗口，不重复TEST查询或补值。生产配置、实际SDK采集及固定版本3个完整CFFEX日盘验收仍待，不增加夜盘。

Relay下一项为CFFEX平仓/可平量及冻结占用、部分成交释放、通用撤单和统一权限接线；正常生产价格继续取Meridian，由柜台返回最终判断。以上工作并行推进，不以OC尚未完成全部常驻功能阻塞Relay离线开发。

### 生产化范围与任务

当前主结论：真实TEST买开/撤成/成交已局部通过，尚不能生产。当时完整计划见[11月19日CTP生产差距与执行计划](ROADMAP_HISTORY_20261209.md#11月19日生产差距与执行计划)，当前排期见[路线图](ROADMAP.md)。17:46按用户要求切回TEST，但今日CTP实测仍暂停；19:33仅启用Relay持续收件及网页持久结果展示，见下节。以下OC开发安排不授权登录、查询、部署、重启、结算或报撤，后续柜台窗口单独确认。

**用户最新范围：策略只做中金所CFFEX、仅日盘。夜盘开发/验收及SHFE专属交易扩展不纳入本期上线前置。** 保留现有SHFE测评证据及能力，不以其替代CFFEX真实验收。请OC优先确认可交易CFFEX目标合约的仿真环境；此前东吴测评通知只开放SHFE，若当前环境不支持，应另协调，不擅自用生产账户补测。日盘仍需次日持仓/TradingDay/结算和重启恢复，不新增夜盘运行任务。

**资金BizType最新安排（11-19用户确认）：** 请求继续使用SDK的`THOST_FTDC_BZTP_Future='1'`。11-17显式请求hex31、响应hex00的事实和失败原文不变；暂按疑似仿真环境差异搁置专项排查，不能写成柜台已确认根因。等生产环境提供后，在获授权只读窗口核对请求、原始资金行/末页及券商终端；本次不授权自动连接生产或发查询。不要求OC继续重复TEST复测、增加默认补值或设计未知范围协议，也不阻塞普通执行通路减法。生产资金验收仍未完成，不因延期放开资金风控或交易权限。

### OC计划回签记录

11-19用户转交OC计划：接受先做普通执行路径减法，再补准确事实、常驻存储/断连/次日和生产部署；复用已有事实查询、SQLite导出及按日结算记录，不重做。此回签仅表示任务安排已接受，OC明确尚未改代码、启动或连接柜台，不将CT-P0任务标为实现/验收完成。

- 回签中的“至少3个完整交易日及所需夜盘”含旧口径，应按用户最新范围改为“固定版本、CFFEX至少3个完整日盘交易日，覆盖次日持仓/结算与恢复，不含夜盘”。正常运行不依赖定期重启；重启仅用于明确安排的专项恢复测试。
- 固定“命令超过5秒拒绝”纳入减法盘点，不能由Relay直接复制成另一层固定规则。命令业务有效期由Relay定义；心跳/行情新鲜度与命令有效期是不同概念。若需OC执行Relay明确给出的截止信息，先核对既有契约及最小必要表达，不单方增加wire字段，也不把删除固定5秒理解为允许迟到命令无限期执行。执行未知仍不重发，拒绝应关联原命令并说明阶段。
- 首个交付聚焦正常报撤通路、独立撤单调度及普通错误后继续；给出删除/保留项、版本和相关回归即可，不先扩建恢复工具或要求重签整套材料。CFFEX可用仿真环境及目标合约仍待实际确认，不以本次计划回签或SHFE样例视为已具备。
- Relay并行推进持久命令列表的终端接入、持续收件/业务投影及CFFEX开平/撤单，不等待OC全部完成。最后核对的rb2701多头2手保留历史事实，不自动平仓；今日暂停和现有环境/权限不变。

请OC按下面顺序推进，不再增加测评审批/业务对账/恢复平台，也不需要等待新的原则回签：

| 顺序 | OC具体交付 | Relay同步工作及验收边界 |
| --- | --- | --- |
| 1 普通命令通路 | 正常主入口支持CFFEX目标合约的B/S、实际适用的开平、手数和限价原值；明确O/C/CT/CY中哪些适用，不照搬SHFE规则、不静默改写意图。删除剩余测评次数/时段/买开1手和隐式行情门禁，保留路由/编码/幂等/未知不重发。报单准备/查询与撤单实际调度独立，拒单/拒撤仅失败该次操作 | Relay先离线补CFFEX平仓/可平量/今昨仓数量与费用/部分成交及通用撤单；明确拒撤后只能由Relay新尝试，未知不重撤。停止新单不等于关闭撤单；不以心跳true代替SDK调度验证 |
| 2 准确完整事实 | 资金请求明确传`'1'`、响应原值和原失败保留；BizType专项按上述安排延至生产只读验证，不追加仿真兼容。外部拒单空SysID、附带合约行、原始错误、完整末页继续保留。不因一条外部关联失败退出本地交易链路，也不删行声称标准查询完整 | Relay负责外部身份/经济账本/关联，不要求OC处理产品净值或策略准入。对照已留存样本；生产只读验证时再判断是否存在实际契约差异，不预先假定响应一定补齐 |
| 3 正常常驻存储 | 按需访问及身份存储替换、持久历史与有界热状态；保留命令别名、幂等、dispatch、outbox/ACK、未知责任。给出已验证容量、满额行为、导出及恢复方式，不用删历史续额度 | Relay正常worker及持续投影、历史命令API和终端。SQLite增量写/当前责任只读导出按已交付继续，不重复开发；有未决责任的状态不能靠更换目录绕过 |
| 4 短断连及跨日 | 实际网络/Redis短断连的有界重连和代次变化，恢复连接不自动再发未知报撤；次日TradingDay原样上报并重取必要事实。接收Relay明确结算决定，同账户/日的已成功或未知确认不重复 | Relay统一CFFEX目标品种日盘时段、动态权限、风控和按日结算政策；不照搬SHFE测评时段，不规划夜盘。OC不维护第二份业务授权日历；生产使用Meridian价格，OC执行原意图并返回柜台真实判断 |
| 5 部署最小差异 | 正式账户/前置/生产模式可配置、单实例、持久目录、日志与退出留证；向东吴核实实际硬件采集上报是否通过，而非只查看宿主机序列号 | Relay配置生产账户/独立数据范围、只读验收后由用户明确开放小规模交易。不复用TEST账户状态或只改Redis前缀上线 |

每次交付只需版本、实际改动/剩余项、最小原文样例和相关测试结果。wire不变的内部修正无需逐轮重签；有字段语义差异才给一份差异说明。现有离线假SDK是测试替身，继续保留用于回归，不建自己的模拟柜台。与Meridian的合约/行情协调由Relay负责，OC不必对接Meridian。

下一轮实际TEST矩阵：CFFEX目标合约的买开/卖开、买平/卖平及今昨仓核对、部分成交后撤剩余、明确拒单/拒撤后继续、准备/查询中独立撤单、重启后原挂单核对、断连与次日持仓/结算。需要的方向/数量由Relay在授权窗口按真实可平量选择，不自动处置今天最后核对的SHFE 2手多仓。目标是正常服务通过至少3个完整日盘交易日，不安排夜盘，不再用一次SHFE报撤成功代表CFFEX可生产。

Relay持久报撤命令列表API及终端“报撤命令”已于11-19 18:48发布TEST，SDK源码完成、wheel未发布：关闭交易、OC已停止时仍可追查登记/发布责任。真实只读核验当前固定路由7条命令、4个委托，列表不将published解释为柜台受理/撤成，撤单命令另列原委托状态。只更新TEST网页/API，生产开关、OC进程、真实查询/交易及现有账本未修改；今日CTP暂停继续有效。

### 11月19日TEST持续收件启用

19:33已在当前TEST环境启用`relay-ctp-worker`，固定路由`test/ctp_4900/300052141/300052141`，目标为既有session `ctpproc-bab49198986129e46b7970c2391b231e`、代次1、TradingDay20261119。原来源/run_id/epoch/组均复核一致；从PG原owner/cursor显式接管，不重建Stream/消费组，不从0重收或重放命令。

| 核对项 | 实际结果 |
| --- | --- |
| 数据库与备份 | 仅`relay_ctp_dongwu_20261117_test`；完整`before.dump`及目录校验通过，SHA256 `136259eed8d7c39175e9cbd6f8b58984ca0ba258c6883180ddf487c96841bf90`。备份后事务补缺迁移47/49/50，证券及生产库未改；未做备份恢复演练 |
| 回执持久分发 | 当前目标13条：6完整查询、5命令accepted、2failed，invalid=0；32号订单查询保留`order_association_pending`，43号撤单保留`execution_action_or_target_unavailable; no SDK dispatch` |
| 原文及去重 | 固定路由24条reply/10条event在迁移前后均与Redis逐条原字节/SHA一致；事件仍10条delivered、4委托/2成交，未重复计数。11条其他会话reply继续pending/foreign_publication_target，不强制交接或冒充缺失 |
| 运输与健康 | 原reply位点`1795056099461-0`、event位点`1795056077500-0`保留；owner由服务事务接管，当前值从PG读取。双路健康running；query17/trade7及内容摘要不变，OC两命令组pending/lag均0 |
| 网页/API | 已更新TEST API，桌面1600x1000及手机390x844只读验证通过：18持仓行、7条报撤命令，其中6条当前会话回执；失败撤单的关联订单仍全部成交，另两单仍已撤单。原资金失败、旧会话成交待核验保留 |

受限配置`.runtime/ctp-capture.test.json`，服务ID `dongwu-test-capture-20261119`；`project_local_events/project_replies`显式为true。PID文件`.runtime/run/relay-ctp-worker.pid`；证据、持续日志和浏览器结果在`outputs/recovery/ctp_capture_activation_20261119/`。凭据仅由现有受限配置传入子进程环境，未写进材料。不要并行启动旧capture脚本抢占同一owner，不自动重跑首次接管。

这是**保留数据的真实收件/投影启用**，没有新增柜台查询、报撤或结算，也没有重新登录/重启OC。原2手多仓及用户暂停安排不变；终端报撤关闭，华鑫和生产权限未改。worker未安装自启动/自动重连，也不会跟随新session或TradingDay自动改变投影目标；线上故障注入、实时新增回包及完整交易日稳定性仍待。

最后OC心跳为18:09:54 `stopping`，原因`readonly_audit_limit_or_external_change`，不是当前登录/可交易证明。Relay收件健康只代表自己的接收链路。请OC将该真实停止原因纳入既定常驻容量工作核对，区分实际审计容量与外部修改；不据诊断名猜定根因，不要求为此重发查询、清审计或临时重启。本轮无新wire需求。

### Relay持续收件服务入口

11-19完成独立入口`cmd/relay-ctp-worker`、显式配置和服务owner持久化，复用既有双路接收、PG单owner锁、位点、健康及本地事件投影。先完成源码和隔离验证，随后按上一节启用TEST；以下是接口与剩余边界，不等于生产部署。

| 能力 | 本轮交付及限制 |
| --- | --- |
| 进程生命周期 | 显式`--run`才连接；默认及`--check-config`只做离线校验，不读取凭据。运行至SIGTERM/SIGINT，无进程倒计时或单次收件条数退出；每次读取、事务超时和累计存储上限仍保留 |
| 独立配置 | `config/ctp-capture-service.example.json`仅虚构示例；要求TEST范围、独立`_test`库、来源/run_id/epoch/组及明确目标会话。不从active-config自动发现，不创建Redis流/组、不ACK OC |
| 首次接管 | 停止旧读者后提供原reply/event的owner/cursor；没有已有接收记录才可为空owner/0-0。迁移000049新增服务归属表，服务ID和来源绑定不可静默替换；已在上述独立TEST库启用，不自动迁移其他库 |
| 后续续读 | 服务归属与接收器新owner同事务提交，真实cursor仍与原文同事务保存。同服务/来源重启从PG续读，不依赖抄日志；其他读者接管后拒绝续读，不自动抢回 |
| 故障收尾 | 任一路失败停止两路并关闭健康，保留最终位点；SIGTERM期间已开始的健康写入有独立2秒收尾期限，防止取消信号提前断开持锁连接。写入失败仍报告，不被正常退出掩盖 |
| 业务投影 | 默认raw-only；显式`project_local_events=true`复用指定会话内、已登记发布的本地订单/成交/拒撤投影；新增独立`project_replies=true`保存关联命令的回执及完整查询结果。原文交接与结果同事务，外部订单/成交的经济账本仍不自动应用 |

离线校验示例，不联网、不启动接收：

```bash
go run ./cmd/relay-ctp-worker --config config/ctp-capture-service.example.json --check-config
```

真实启用需要先确认旧收件器停止、当前绑定/位点及目标会话，完成对应独立TEST库的迁移，再提供受限配置和`RELAY_CTP_CAPTURE_REDIS_URL`、`RELAY_CTP_CAPTURE_DATABASE_URL`，显式`--run`。示例中的零指纹/虚构身份不能作为真实配置；不要将凭据写进示例或命令输出。API/worker不会自动执行迁移或打开交易。

仍未完成：自动短断连恢复、会话/TradingDay跟随、外部订单关联、存储保留及生产部署。原文每流50,000条/64MiB及路由审计等既有限额没有取消，满额停收，不删除历史续额度。收件健康不等于业务完整，也不单独构成交易授权；原始接收可以留存其他会话原文，但不会因此自动改变投影目标或放行新会话。

验证：全量Go测试/vet、CLI离线护栏以及独立Unix socket PostgreSQL/Redis的race回归通过。覆盖首次显式接管、三轮续读、竞争读者拒绝、事务回滚、输出失败、来源变更、当前本地事件投影，以及实际worker子进程SIGKILL后重启/SIGTERM。停机竞态由确定性回归覆盖；无共享Redis/OC/业务库操作，非在线稳定性或断电验收。复现见[测试入口](../tests/README.md#ctp持续收件服务隔离回归)。

### 命令回执与完整查询持续分发

11-19后续已接通`project_replies=true`，产品默认关闭、上述TEST配置显式开启；迁移000050与网页/API部署见启用记录。无需OC新wire，也不要求日常手工提供SDK审计作为正常收件前置。

- 只接已登记且发布确认成功的命令，严格绑定账户/路由、来源/run_id/epoch/组、发布时会话/代次/交易日及请求关联。发布未知、未知origin、其他会话目标、已有独立审计批次及暂不支持的批量交易回执保留原pending和原因，不自动认领或重发。
- 四类查询及独立合约事实查询复用现有分页/字段校验。缺页保持collecting；失败保存原code/message；完整空持仓/委托/成交才表示该次结果为空，空资金不能当零资产。无人工审计时`native_audit_verified=false`，不能将OC报出的ticket/SDK ID当独立原生证明。
- 新表`futures_reply_results`保存结果和SHA256，原文仍在收件表；结果与`reply_command_id`交接同事务。重启从持久原文续组，完全重复不重复业务行；后到矛盾使结果invalid并撤去候选，不能被后续重复成功页洗回ready。每命令最多256条/8MiB输入，满额明确停止、不删证据。
- 单笔报单/撤单的accepted/failed只记命令回执，`order_state_changed=false/retry_safe=false`。不据accepted造working/filled/cancelled，也不据失败自动重报；独立拒撤事件及真实订单状态仍走原事件链路。
- 终端和API读取持久结果：查询`response_persisted=true`、完整时`state=response_ready`；`reviewed/business_published`不冒充true。命令列表增加可选`response`，页面分开显示发布状态、OC回执、关联委托状态。查询结果可展示，不等于外部经济成交已入账或当前风险/资金准入已通过。

隔离回归覆盖四查询、OC九组原事实输出/六组失败回执、分页重排及跨重启、迟到冲突、旧owner拒绝、事务回滚、原文损坏、来源变化、回执不改订单和实际worker接线；桌面/手机浏览器使用全拦截合成API，无柜台/业务Redis操作。迁移降级在已有结果时拒绝，不以回滚删责任。

下一步推进CFFEX平仓可平量、通用撤单及外部经济事实关联、容量/恢复；本轮启用不等于整日稳定性或生产验收。暂时故障恢复只能续读原输出，不发布新命令或改变未知报撤结果。

OC继续本节已确认的普通执行通路减法、准确事实及常驻存储任务，无需为命令列表或Relay服务生命周期新增协议/二进制交付；实际wire语义变化再给最小差异。范围仍仅CFFEX日盘，不增加夜盘或新的测评授权层。

## 11月19日10:44暂停并恢复生产

用户明确要求今天暂停CTP、切回生产，Relay已执行环境切换；无本机测试报撤/收件脚本运行，不再继续当天测试。宿主机OC进程未由Relay停止，也未向其发送停机、查询或交易指令。测试账户rb2701多头今仓2手保持原样，已撤成订单不变，原文/独立PG/位点保留；不自动平仓或重放。后续测试须用户明确恢复，不以历史授权或OC常驻作为继续测试许可。

生产恢复API及独立worker，沿用今早已授权的6830/5768交易配置，其余四户停用；生产期货入口仍关闭，不把测试路由带入生产。本轮保留schema46、未迁移、未补跑任务、未确认结算。生产两柜台在线且总lag/pending DLQ为0；API仍有三项既存流错误告警，保持原证据，不因切换成功清除。

## 11月19日10:40追加两轮结果

用户要求继续测试，Relay在相同固定TEST路由、session `ctpproc-bab49198986129e46b7970c2391b231e`、代次1/20261119下追加两笔，每笔买开rb2701/SHFE投机1手。每轮显式刷新测评原生事实，报价5124；未切环境、重启OC、重复结算或处置早上仓位。

| 本轮 | 委托身份 | 真实结果 |
| --- | --- | --- |
| 命令39报单/40撤单 | `relay-ctp-exec-20261119-1795056050818927415`，OrderRef000000000018、SysID6342 | 10:40:53.110 cancelled，成交0；两事件已入账，无冲突 |
| 命令42报单/43撤单 | `relay-ctp-exec-20261119-1795056075035784323`，OrderRef000000000019、SysID6349 | 10:41:16.729 filled，TradeID630、5124成交1手；working/filled/fill三事件入账，无冲突 |

第二笔撤单命令entry `1795056076807-0`，OC回执entry `1795056077930-0`：failed/BROKER_CANCEL_REJECTED，`execution_action_or_target_unavailable; no SDK dispatch`、failure_stage=command_admission、sdk_calls=0、order_state_changed=false。这是目标已成交后的OC本地失败，不是柜台SDK拒撤或成功撤成。成交在本地检测到后立即停止追加，未重撤、改价补单或自动平仓；操作脚本退出2是遇成交的停止路径，不是OC进程崩溃。

前后持仓查询命令37/44均完整18行，10:40:41 rb2701多头今仓1手、10:41:39变为2手，冻结0。终端显示6342 cancelled/0、6349 filled/1，原5754 filled/1及6196 cancelled/0不改。10:41:56两命令组pending/lag均0、DLQ0；失败后只读查询成功、会话继续ready。仅证明此次错误后继续运行，不代替全错误矩阵或全天稳定性。

证据：`outputs/recovery/ctp_state_loss_20261119/trade-024048.791304557/`及`trade-024113.012486148/`；后者`unexpected-execution.json`保留触发停止的真实订单。最后持仓证据`live-024139.194768317/`。最终event owner `bb7f4f49f0f86fd4438ea1b40b8d5604159b1340f8fc765029b191cc94e1b37a`、cursor `1795056077500-0`；reply owner `c67bb9f4dc536801cfffd660126d2645dd67d75ef8b297030857246fa30de049`、cursor `1795056099461-0`，有限接收器均已停止。当前rb2701多头2手，后续任何处置按用户指令，不将“继续测试”解释为自动平仓。

## 11月19日10:34新版执行报撤通过

固定TEST路由`ctp_4900/300052141`，新鲜心跳确认session `ctpproc-bab49198986129e46b7970c2391b231e`、代次1、TradingDay20261119，登录/结算已就绪。本轮未重启OC、未再次确认结算、未切换环境或修改生产权限。

- 当前会话初始化：命令32订单标准页仍`QUERY_FAILED/order_association_pending`，不冒充完整订单快照；原生快照与执行能力随后就绪。命令33持仓查询完整18行，命令34显式原生事实查询完整成功；持仓已通过终端回包校验显示，独立SDK审计标志仍false。
- 命令35：`relay-ctp-exec-20261119-1795055664555742760`，rb2701/SHFE买开投机1手、限价5124；cmd.trade entry `1795055664606-0`。真实working event `1795055666466-0`，OrderRef `000000000017`、OrderSysID `6196`。
- 命令36：`cancel-relay-ctp-exec-20261119-1795055664555742760`，cmd.trade entry `1795055666606-0`。10:34:27.139收到真实cancelled，event `1795055667758-0`、累计成交0；不是用accepted回执代替撤成。两回执均accepted，原文保留；两订单事件已正式投影、无冲突，终端本地订单显示cancelled。
- 10:37:16只读复核两命令组均pending=0/lag=0、DLQ为0。PG回执原文仍pending表示尚未转交业务处理，不等于OC命令PEL积压；不为清零改delivered。早上SysID5754已成交的1手保持原样，没有自动平仓或重复补单。

证据目录：`outputs/recovery/ctp_state_loss_20261119/trade-023422.583058285/`。成功撤单及result保存后，操作脚本收尾因两路使用同一个`final-capture.json`触发不覆盖保护、退出2；实际报撤不重发。已将文件名拆为final-event/final-reply，并独立完成只读双路接收/投影核验，保留首次输出及异常。最终event owner `6da54a1410d5efe055d551d1ef61663eaa2d3713ac9e0a69273b0c241578920e`、cursor `1795055667758-0`；reply owner `ace7bb1b0ab0d5ebbfb89bb4eb258b08b6b138489d1c0dc9a5fd58d916e21c11`、cursor `1795055666869-0`。双路接收器已正常停止，不冒称线上常驻收件。

本轮证明新版执行链路真实报单/撤单及Relay落库可用，不代表所有准备期并发撤单、外部标准订单、资金BizType、全天稳定性或宿主机SDK硬件采集已验收。未取得本轮OC原生审计逐字节对照，`oc_native_audit_verified=false`保留。5124是本次真实测评行情下限，本笔未成交，无需按用户条件再降低价格补报；实盘仍以Meridian定价。

## 11月19日职责定版与减法优先级

用户再次明确：**OC是柜台协议适配与可靠消息转发程序，不是第二套交易管理系统。** 本节为后续开发及验收的现行边界；下文按日期记录的测评profile、逐单行情门禁、历史恢复前置等不再作为新增或长期保留这些功能的依据。职责确认不等于代码已删除、运行版本已部署或联调已通过。

| 责任 | Relay决策 | OC保留的执行责任 | OC应删除的重复业务条件 |
| --- | --- | --- | --- |
| 授权与时段 | 账户/策略权限、下单和撤单独立开关、交易时段、数量与风险额度 | 可信入口、环境与账户路由、命令身份及SDK可调用状态 | 第二套审批、测评次数/时间预算、独立业务授权profile |
| 价格与数量 | 行情来源、委托原价和数量、资金/持仓风控及策略准入 | 无损字段编码、SDK类型/长度/范围可表达性、柜台原始错误返回 | 隐式逐单行情查询、行情时效/涨跌停/保证金等重复业务准入、擅自改价改量 |
| 查询与账表 | 是否查询、完整性消费、外部订单关联、业务对账与清算 | 请求调度及柜台流控、真实行/错误/末页、明确无法转换部分 | 全账户账表闭合、外部回放关联或旧pending清零作为无关本地交易前置 |
| 撤单 | 原单选择、最新真实订单状态、撤单意图与权限 | 编码目标身份、调用撤单SDK、独立关联拒撤/撤成结果 | 将报单准备、行情查询或新单业务权限作为撤单门禁 |
| 结算确认 | 是否确认、账户及目标交易日 | 仅执行明确请求，记录调用/真实响应，结果未知不重复执行 | 自主决定确认、按测评启动过程隐式授权或增加审批流程 |
| 持久转发 | 业务账本与后续处理 | 原文、命令关联、基本幂等、dispatch/outbox/ACK和未决责任 | 为测试另建业务恢复、清算或模拟柜台平台 |

SDK或柜台规定的必要字段、认证/登录及流控不等于业务风控。确实不能调用时明确报告本地原因；实际调用后的同步返回与异步错误如实关联。不能以“转发”之名冒充执行成功、丢失未决责任或重发结果未知的报撤。普通拒单、拒撤、报价或参数错误只结束对应命令，不退出进程。未知动作/损坏报文及存储故障按受影响范围留证隔离，不借此扩大账户业务限制。

### 先改现有链路，不增加功能平台

1. **P0 撤单独立。** OC解除`!held_trade`对撤单心跳及实际调度的共同限制，报单准备/行情查询不阻断无关撤单；执行能力发生变化时及时发布真实状态，不只修改布尔值。必要SDK串行约束如确实存在，记录具体调用条件，不将其包装成账户授权。Relay同步调整对`trade_preparation_pending/trade_response_pending`与撤单能力的解析耦合，撤单继续依据真实目标状态，不能以账户级ready代替订单可撤。
2. **P0 删除OC逐单业务准入。** 撤除正常execution路径的隐式合约/盘口查询及价格、数量、资金风控前置，删除测评次数/时段与重复审批。独立事实查询仅响应Relay显式请求，不是每单必须完成的流程。现有安全编码、账户路由与幂等不得删除。
3. **P0 Relay清理配套依赖。** 新版执行模式已解除原生全量快照及OC逐单行情检查依赖，见下节实际实施状态；OrderRef唯一性只约束新单，不约束已有订单撤单。不能单边忽略当前版本真实的不可执行状态，完整外部标准投影、持仓/行情查询成功不作为OC正常执行的重复前置。
4. **P1 退出临时边界。** 盘点剩余assessment配置、state-loss标记及旧模式入口，按已核对责任清理正常运行依赖。删除或解除一个临时标记只完成该项，不标记职责收敛整体完成。环境隔离、原状态及已发生事实不清除，幂等及未知不重报持续保留。

OC下一轮只需给部署版本、实际删除/仍保留的条件及原因、精简后的真实心跳/失败回执样例和定向测试结果。Relay负责配套接线并协调行情，不让OC对接Meridian；无需新增大材料包、审批层或重复原则回签。本次文档更新不发送查询/报撤，不重启或改变在线权限。

### 11月19日 Relay 配套整改

限定新版 `authorization_owner=relay` 的执行模式，不扩大旧测评或生产权限：

- 撤单独立于报单准备、等待报单响应及新OrderRef分配就绪；仍核对OC真实可撤能力、Relay撤单权限和目标订单最新事实。不会因旧心跳禁撤而假定实际可撤。
- 发布器及终端权限判断不再强制`full_native_current_session`、全量原生订单快照或`local_orders_only`。快照未就绪仍按false展示，标准查询失败仍是失败，不改写为完整空页。
- OC的`per_command_native_validation`可为false或不再输出，`constraint_symbol`可省略；Relay不要求OC隐式逐单查行情。若继续输出，仍校验类型，不把字符串false当布尔false。
- 四项快照诊断可以整组省略；如输出则保持原有自洽检查，不允许缺一部分或镜像矛盾。其他现有wire字段保持不变，不要求OC新增协议或版本标记。
- 路由、环境、当前session/代次/TradingDay、显式执行能力、结算事实、传输恢复状态、真实阻断、幂等和未知不重发保留。仅缺外部标准投影的延期项不等于已处理；明确的经济/执行冲突不能当普通外部回放忽略。
- Relay继续负责行情来源、原委托价和数量、权限与交易时段；撤单不查行情。Meridian实盘来源与东吴独立测评来源继续明确区分。

全量Go测试、相关包race及vet通过；临时PostgreSQL和独立Unix socket Redis定向race回归通过，覆盖持久发布/未知不重发、撤单幂等、来源/会话/目标不符、成交后禁撤、取消旧快照门禁后权限仍生效。隔离测试首次因本机Redis依赖库未配置而启动失败，补充已有工具目录的LD_LIBRARY_PATH后重跑通过，未修改共享Redis。

北京时间10:15已构建更新TEST API及五个CTP操作员CLI；API进程1531983，Redis/数据库正常，环境仍test、线上权限配置未改。10:15:53终端只读接口确认当前会话和已成交委托仍可读。未重启OC、未发送新柜台查询/报撤、未重复结算确认；网页CTP发送配置仍关闭，收件器需在联调时按原owner/cursor明确续接。此处不宣称OC实际调度修正或今日成功撤成。

**OC最小配合事项：** 修复实际撤单调度与`held_trade`耦合，能力变化及时发布；删除执行路径的隐式行情检查和重复业务审批；普通失败只返回对应命令结果，未知执行不重发。宿主机更新后仅需给版本与实际session/代次/TradingDay，无需新大包。沿用账户路由与状态，不重复确认今天已成功的结算；原始SDK请求/回调和发布身份继续可取证。若还要删除上述未涉及的字段，给实际JSON差异即可，不新增恢复平台。

### 10:00实测与撤单耦合核对

Relay已核实TEST路由`ctp_4900/300052141`、session `ctpproc-0355c88300641929f8d3558d828c845f`的一笔买开：rb2701/SHFE、1手、5124；message `relay-ctp-exec-20261119-1795053644414984744`、OrderRef `000000000016`、OrderSysID `5754`。10:00:45.465 working，10:00:46.614 filled，TradeID451、成交1手。命令30已发布，原始受理回执及3条事件已入PG，3事件正式投影成1订单/1成交、无冲突；终端接口显示filled。没有撤单命令、补单或自动平仓，本轮新增长仓1手，不等于完整账户持仓快照。

OC随后报告本地审计：10:00:44.548进入报单准备，44.564因`held_trade=true`将报单/撤单一起关闭；45.411调用SDK请求12，45.726发布working，46.049才发布撤单恢复心跳，46.614成交。OC定位`ctp_assessment_runtime.cpp:643`的`!held_trade`耦合；此处时序来自OC反馈，Relay未另行收到并独立核验这批本地审计文件。working发布后约323毫秒最新心跳仍禁撤是待修问题，但不能据此断言更早恢复就必定撤成。本轮**报单/成交链路通过，撤单未完成，职责收敛未完成**。

验收重点：报单准备期间已存在的可撤单不受影响，实际撤单SDK可被调度；能力变化及时可见；报价缺失/普通拒单后继续服务；Relay关闭新单而允许撤单时OC不再追加业务否决；字段不能编码则准确拒绝且不调用SDK；重复命令与未知执行不重报；真实working、fill、cancelled分别核验，不用accepted或进程存活代替完成。离线可注入上述竞态，真实联测另按用户授权安排，不为补撤单验收继续自动增加仓位。

## 11月19日宿主机只读订单取证结论

本节是09:16:53单次查询的历史核验，不是新的结算/报撤授权，也不改变现有只读保护。

- 来源：`reference/query-audit.jsonl.gz`，压缩文件SHA256 `54d52eba38becbf7aa1b319c8f24fac68697164e5ca2292b80ab2d8b83719b4f`。解压后2595条连续审计、每条摘要及scope校验通过，覆盖08:35:23至09:18:58；摘要链不是券商签名。
- 当前路由`test/ctp_4900/300052141/300052141`，session `ctpproc-0ba58176f8c25821cc0658f7e7309c11`、代次1、TradingDay20261119。
- 命令20、origin `relay-state-review-20261119-1795051013414640745-0`，ticket1/SDK3；接收序号2468、原始结果2469、发布2470、持久ACK观察2471。原请求及reply物理ID/body逐字节与Relay留存一致。
- SDK同步0，真实末页存在，原生结果completed、3行、callback_error=null。`raw_application=applied`指原生驱动快照；标准reply仍为failed/QUERY_FAILED/order_association_pending、snapshot_applied=false。两者不能互相替代。

| InstrumentID | InsertTime | OrderRef | LimitPrice | 委托/成交手数 |
| --- | --- | --- | --- | --- |
| ad2701 | 09:15:24 | 1 | 21100 | 1 / 0 |
| ag2701 | 09:16:34 | 2 | 10900 | 1 / 0 |
| ag2702 | 09:16:52 | 3 | 10900 | 1 / 0 |

三行均为SHFE、BrokerID4900、UserID/InvestorID300052141、FrontID5、原生SessionID1291584233，Direction=1、CombOffsetFlag=0、CombHedgeFlag=1。OrderStatus=5与OrderSubmitStatus=4同时保留，StatusMsg为`50:已撤单报单被拒绝SHFE:价格跌破跌停板`；这是报单拒绝事实，不能冒称完成了一次主动撤单测评。

三行OrderSysID的首字节均为00，按C字符串解码均为空。后续`ORD:00000000/01/02`残留字节只留审计，不跳过NUL拼成交易所编号。现有以有效SysID构建外部订单身份的规则不能覆盖这些行；文件没有提供逐行标准转换内部调用栈，不能将推断冒称源码独立验收。与昨日rb2701/OrderSysID39429/OrderRef000000000008不相同，不挂接昨天的origin，也不能仅凭终端标识猜报单客户端。

成交查询未发送的原因也已找到：09:16:53.933心跳为`accepting_query_commands=false/query_scheduler_busy`，09:16:54.954恢复ready；Relay登记命令21的时间09:16:54.696落在中间。命令21无publication记录，当前Redis仅订单查询一条。这是发布前串行调度门禁，不是柜台成交查询失败。后续Relay应等待新鲜ready后再显式发布尚未发送的查询，不对发布未知命令自动重试。

下一步职责：

1. OC保留上述完整原生拒单、空SysID和原错误，不删除行、不补SysID、不伪造origin；无标准身份时不冒充完整标准页。处理无SysID外部拒单的最小表达须双方确认，不新增恢复平台或更换路由来绕过。
2. Relay负责在当前会话就绪后继续成交及持仓只读核对；本次材料没有这两类结果，不能称为账户无持仓/无成交或已解除历史责任。
3. 此次失败查询已有完整证据，不为取相同证据重复查询。保持同一路由/新state及原状态丢失记录；不自动解除`state_loss_read_only`，不把普通查询、原生快照ready或ACK视为结算确认/交易授权。

核验输出：`outputs/recovery/ctp_state_loss_20261119/oc-audit-review/{report.json,review.json,evidence.jsonl}`。既有Go receiver离线检查通过；原查询接收期限已过，未延长期限、未登记迟到业务批次，也未将失败原文改为成功页。原始reply仍在独立PG持久收件中。

## 实盘定价边界（用户确认）

实盘以Meridian行情作为定价依据，策略或交易员决定委托价格，Relay负责授权、账户/合约映射、基本参数与行情有效性检查；柜台负责最终价格范围、保证金、持仓及交易权限等报单校验。保留真实拒单/拒撤与原命令关联，不自动改价或重报。

不把OC逐笔查询原生盘口、双源报价一致性或本节之后的原生事实有效期作为实盘发送的额外前置。行情缺失或明显陈旧时不伪造报价，也不静默切换来源；正常实盘报价与柜台的差异交由柜台实际受理结果判断，不另造一套重复柜台风控。

下述`oc_test_native_facts.v1`只用于东吴测评柜台行情与实盘显著不同的特殊TEST场景，不是实盘默认定价方案，也不要求所有TEST柜台采用。买一减10tick、买开一手及原生动态5秒等均是该测试路径的边界，不推广为生产策略规则。本次只明确设计与后续开发方向，不改变现有运行权限或提前删除尚在联测的OC保护。

## Meridian定价分流已接线

### 本地事件持续投影（11月19日增量）

Relay现有双路收件入口增加显式`--project-local-events`，不是新服务或OC协议。只在`--stream-role both --follow --capture --persist-test-replies --persist-test-events`及原有TEST账户、独立数据库、target/checkpoints参数齐备时运行；不带capture仍仅离线预检，不读连接凭据。未提供新开关时行为仍是原文收件。沿用原迁移至000048，本轮不新增表、不部署或修改运行配置。

本地订单/成交必须匹配已登记意图、原命令origin及**published**发布记录，发布目标必须与显式target的source/run_id/epoch/group/session/TradingDay/代次完全一致；事件还核对自身会话、日期、原生账户和委托字段，不从首条回报建立权限。新登记且确认发布的命令会在后续扫描中识别，无需为每笔更新文件。撤单拒绝复用既有独立尝试处理，不改原委托为cancelled，不自动再撤。真实事件wire未携带的字段不补造。

复用EventStore/TradeStore并将原文`delivered`、事件接收和业务应用放入同一事务；处理失败回滚转交，原文仍pending，下次显式续接可再处理，不重发交易命令。重复消息/成交沿既有身份机制去重，成交先到保留成交事实而不补造订单。同消息矛盾或成交经济事实冲突留证并停止本轮、关闭收件健康；重启仍检查该日账本及已转交事件冲突，不靠重启消除。分页有界、延后项不阻挡后续行，完整循环后重扫；保留原容量上限，不宣称无限运行或自动跨日。

外部订单、未登记/发布未知、其他会话、非法或意图不符回报继续保留原文pending，并输出本页deferred原因；不为清零强制ACK/delivered。查询reply仍只收原文，独立查询核验与完整分页规则不变，不将accepted回执改成订单终态。历史上已由其他处理器转交的业务pending仍归原流程，本入口不抢占。进度模式为`test_resident_local_event_projection`，`local_projection`给本页scanned/applied/conflicts/deferred/cycle_complete，`business_authorized=false`仍表示没有交易授权。

正常停止、来源变化、事务错误和已认定冲突沿双路联动停收及HTTP健康门禁处理；只有显式确认旧收件器停止后才可用实际owner/cursor续接。换会话/交易日不自动更新target，不搬旧身份。无需OC新增动作或交付材料。终端现有本地订单原文视图保留，成交账本展示统一、查询/外部业务分发和线上常驻部署仍待完成，不把本轮记成完整账户快照或在线验收。

验证：全量Go测试及vet、相关包race和隔离PG/Unix socket Redis回归通过，含CLI显式投影、重启不重复入账、成交先到、拒撤不改变委托、错误/冲突留证、事务回滚和收件健康关闭。`applied`是本页处理的回报条数，不是新增经济成交数；重复回报可被处理但不重复生成成交事实。测试只用本地临时服务和合成命令/回报，没有访问共享TEST柜台或发真实报撤。

### 收件健康与HTTP停发联动（11月19日增量）

Relay双路收件器新增独立TEST PG健康记录，HTTP报单/撤单服务、SDK所用HTTP入口及终端权限展示共同核对。无需OC增加动作、心跳或授权层。本轮仅源码及隔离测试，未部署、迁移业务数据库、切环境或发送真实命令。

- 新表`futures_capture_health`（迁移000048）记录独立收件进程owner、scope/source/run_id/epoch/group、reply/event最后成功检查时刻及各自接收owner；不保存凭据。使用PG会话锁约束同路由双路进程，不改原始inbox和owner/cursor。
- 两路均成功核对来源/位点后才为running；每轮成功检查用PG时钟续期，任一路超过15秒未续期不准入。初次尚无输出流但绑定有效且位点仍为空时可记录等待流，避免必须先下单才能启动收件的循环；已有流丢失不能按首次空流处理。
- 任一路退出标记stopped，另一侧不得重新置running；异常终止或数据库故障无法写入stopped时，依靠短期过期关闭。检查与Redis发布不是跨库原子事务，不承诺故障发生瞬间零竞态；紧邻发布再次检查owner/健康，并将Redis原子发布期限收紧到健康有效期。
- 服务在登记前检查，发布前再次检查。失效且尚未调用Redis时保留已登记命令为not_published；已发布/执行未知不改写，不自动补发、撤单或平仓。同key先查询原记录，GET责任核对不依赖收件健康。
- 终端账户增加`capture`状态；有效报撤按钮同时受其约束。收件正常仅证明原文采集在工作，不证明业务投影、柜台就绪、清算完成或交易已授权；原有独立权限和心跳检查保留。

部署必须先对**独立TEST数据库**应用000048，再启动双路收件器和HTTP服务；缺表/缺记录保持不可发送，单路capture不冒充双路健康。收件器需要至少两个可用PG连接（一条专用健康owner连接及正常收件连接）。当前仍需显式停止旧收件并用实际位点续读，不安装自动重启或接管脚本。

独立操作员`relay-ctp-trade`仍沿用原显式执行流程，尚未纳入此HTTP健康门禁，不宣称所有发送路径已经统一。持续业务分发、跨浏览器命令列表、动态撤权和在线部署仍待完成。OC按原持久层/恢复/跨日任务继续，无需再交材料或回签本项。

验证：全量Go测试及vet、API/期货/收件CLI竞态检查通过；临时PG与隔离Unix socket Redis覆盖双路启动/停止/续读、互斥owner、缺表/缺一路/超时/绑定变化、发布前停收及同key不重发，定向race通过。测试不使用共享TEST Redis或真实柜台，不是在线稳定性验收。

### TEST终端报撤操作（11月19日后续增量）

Relay已将前序报撤API接入网页：服务端权限及心跳有效期控制显示，原请求编号先保存再发POST，超时/刷新后只GET原记录，不自动重发。页面分开显示命令发布与本地订单回报；撤单独立于新报单和行情。新版execution不再沿旧assessment截止字段误判离线。详见[终端契约](TRADING_API_SCHEMA.md#期货test终端报撤联动源码新增待部署)。

仅源码及模拟验证，未部署或开放线上权限，不增加OC动作/协议或要求新材料。浏览器记录是本标签页便利功能，服务端PG保留正式责任；后台跨设备列表、动态停止和持续消费服务部署仍待完善。东吴不同源测评不直接使用本页Meridian实盘价，仍走已接原生CLI。当前源码按钮接线已完成，下面前序小节的“终端仍只读”描述保留为当时交付边界，线上配置至今未改。

验证：全量Go测试、API/期货/页面race及隔离PostgreSQL责任回归通过，前端28项单测通过。Playwright在1600x1000和390x844分别验证报单、撤单、未知结果、刷新不重发和GET原编号核对；所有API拦截为合成输入，每个视口3次合成POST、1次状态GET，未访问真实Redis/柜台。截图及结果在`outputs/recovery/futures-terminal-execution-20261119/`。同时修正期货价格输入的HTML step基准、UTC行情转换东八区显示及execution会话误标历史采样；这些测试不等同已部署或实盘验收。

### TEST撤单编排（11月19日增量）

Relay已接撤单服务/API/SDK及原责任查询，继续使用既有order.cancel、命令登记、原发布器和原订单事件，不增加OC动作或材料要求。服务端核对原报单、最新event原文和来源，发布前重新检查终态/新成交；账户cancel权限及OC撤单能力独立于新报单和行情。重复key只读原记录，未知不重发，202/published不等于cancelled。

本次为源码和隔离验证，未部署、未发真实查询/报撤、未改线上配置或发布wheel，终端仍只读。当前只覆盖本服务同会话、1分钟内有可撤回报的本地订单，每单一次持久撤单尝试；跨会话、长期挂单、外部单和明确拒撤后的再撤尚待完善。具体边界见[接口契约](TRADING_API_SCHEMA.md#期货test撤单编排源码新增默认关闭)。下一步由Relay接持续回报、动态停止和终端按钮，OC按原容量/连接恢复/跨日分工继续，不必重做协议回签。

验证：全Go测试/vet、API/期货/配置race、隔离PostgreSQL race回归及SDK72项通过。新增覆盖并发同键、发布未知/门禁关闭后重试、权限撤回、终态后working回放、成交先到、Stream数值顺序、发布前状态变化、来源/委托身份冲突及API注入。PG使用模拟发布器，未执行共享Redis或真实柜台联测；不把隔离通过记成已上线。

### TEST发送编排与状态查询（最新增量）

已接服务端Meridian目录/行情准备、现有CommandStore登记、TEST execution发布器、HTTP和SDK。请求只含意图与显式幂等键；路由、权限、目标会话和行情由Relay提供，不增加OC动作。原始精确委托价不改，最终报价/资金检查仍交柜台。全局execution_enabled默认false，独立TEST数据库核对实际名称；账户权限/授权截止及命令组在私有manifest配置，不从OC心跳推导授权。配置按启动读取，不声称动态热撤权已经完成。

重复请求先返回持久原记录，再决定是否需要新证据；相同key改意图冲突，价格尾零等价时保留原始文本。并发在原登记路由锁内重查，仅新登记方可尝试一次发布，不引入新幂等平台。注册后中断、门禁拒绝、发布未知都不因HTTP重试而补发。GET只读原命令/发布责任，不取行情、不访问OC；202仅表示登记，不是柜台接单。

运行配置接线已完成但**没有部署、启用发送、修改在线manifest/库或发布wheel**；终端仍禁发，保持TEST。HTTP目前只接Meridian，不将其伪装成东吴测评盘口；需要不同源原生定价仍用已接CLI。撤单服务见上方11月19日增量，持续回报/动态停止、终端操作联动及在线验收继续推进。既有OC不需新增功能或再次提供大材料包，持久容量/断连恢复/跨日任务按原分工继续，不作为本轮源码交付已验事项。具体参数及状态见[HTTP契约](TRADING_API_SCHEMA.md#期货test发送编排源码新增默认关闭)。以下预检/报价小节为前序增量，仍保持只读。

验证：全Go测试和vet、API/配置/期货定向race、隔离PostgreSQL命令/发布/撤单旧链路及新增并发/重试/权限/数据库身份回归通过；SDK71项通过。PG测试使用模拟传输，不冒称新API已通过真实Redis或柜台验收，共享Redis集成测试未运行。另修正本地授权对象8KiB不足以容纳32KiB行情base64原文的问题，外层限64KiB、行情仍限32KiB，边界与原字节回归通过。没有修改OC wire或行情数值。

### 委托预检与终端操作（后续增量）

新增`POST /v1/futures/orders/preview`和SDK `preview_futures_order`，终端“核对委托”复用该只读入口。服务端使用已配置TEST观察账户和现有Relay账户开关，读取心跳及Meridian目录/快照；不接受浏览器传权限、行情原文或路由。展示Relay账户权限、OC当前接单能力及价格档位三项独立结果，不把OC心跳当授权。原委托价和精度保留，柜台最终风险校验不复制到预检。

这一步仍不登记订单、不发OC查询/报撤、不迁移数据库；`can_submit/command_published`恒false。普通发送、撤单编排及发布前重验仍待完成，不能用预检结果作为命令许可。当前UI支持的开平/多手意图可核对，但超过既有SHFE买开一手TEST发送范围时单列原因。无OC/行情侧新协议需求，无需重新回签或部署OC；Relay源码也未替换在线9092。

覆盖请求注入/重复键/浮点数量拒绝、生产隔离、账户路由/权限及陈旧心跳、精确档位、行情失败与无自动重试；前端覆盖输入变更、晚到结果、期限到达、接口失败与手工submit仍禁发。浏览器使用完全拦截的合成API，不访问业务Redis/柜台；证据目录`outputs/recovery/futures-order-preview-20261118/`。正式启用前核对[预检契约](TRADING_API_SCHEMA.md#期货委托预检源码新增待部署)，不把本轮开发记成在线报撤验收。

验证结果：`go test ./...`、相关包vet及定向race通过；SDK70项、前端34项通过，Playwright桌面1600×1000/手机390×844通过，禁发及无横向溢出均核对。构建仅保留在上述证据目录，未安装至常驻服务、未发布wheel。

### 服务端只读准备入口（后续增量）

已接`GET /v1/futures/price-preview`与Python SDK `get_futures_price_preview`，能力标识`futures.price_preview.v1`；本轮为源码及离线验证，没有部署API或发布SDK安装包。调用方只提供真实合约标准代码和TradingDay，不能覆盖映射、tick、行情正文、URL或授权。由Relay现有配置的Meridian连接依次获取目录/快照原文，严格确认唯一正式目录后复用`PrepareMeridianPrice`；不再要求调用者准备映射/行情文件。目录与盘口均保留数值原文，拒绝上游跳转、非JSON、超量/部分响应和陈旧目标合约。

这是只读报价数据入口，不新增OC动作，不访问交易Redis/PG，不返回交易许可、不挑选委托价；生产配置也只有只读能力，股票/期货权限均不改。两次请求总时限5秒，无自动重试、轮询、陈旧降级或OC行情回退。终端目前仍可沿用既有SSE显示；后续业务编排复用此解析器，不要求用高频HTTP预览替代SSE订阅。

测试覆盖服务端HTTP端到端、目录失效即停止、行情原文/哈希保留、HTML/重定向/大响应拒绝、TEST/生产配置只读及SDK失败不重试；使用本地HTTP测试服务器和合成数据，不是线上行情或柜台验收。字段及错误阶段见[API契约](TRADING_API_SCHEMA.md#期货只读报价准备源码新增待部署)。本轮无需OC或Meridian修改；API/SDK/终端统一交易授权与普通发送仍为下一阶段，不将预览成功等同已放开。

验证：全Go测试、相关四包vet、定向race和Python SDK全部69项测试通过；构建及定向日志位于`outputs/recovery/ctp-price-preview.KLvLHC/`。构建产物没有替换在线服务，未发布SDK wheel，当前线上仍以部署版本的能力声明为准。

沿上述实盘目标先完成可复用的行情准备逻辑，并接入现有TEST execution发布器进行离线验证；**不代表生产期货发送、API/SDK/终端已经开放**。没有修改OC或Meridian协议，也不新增柜台查询前置。

- `PrepareMeridianPrice(raw, mapping, tick, tradeDate, now)`接收现有Meridian HTTP响应或SSE的JSON data正文，采用`futures_market_snapshot.v1`实际字段。mapping和tick来自调用方已核对的Meridian合约目录，不由代码大小写猜映射、不从OC盘口补值。支持SHFE/CFFEX行情身份；发送器原SHFE买开一手TEST范围不变。
- 显式本地`price_source=meridian_futures_snapshot.v1`与原生测试来源互斥。不自动回退、不将旧空来源默认为新Meridian证据。仅新execution接受此来源，旧测评规则保持原样。
- 核对目标合约、源原生代码、交易所、TradingDay、行情会话、ready/realtime及显式非陈旧标记、一档价量与盘口自洽。逐合约交易所时间和接收时间各自最多5秒，允许250毫秒未来时钟偏差；不能用全局缓存新鲜代替目标合约，也不把夜盘自然日期当TradingDay。
- 价格数值保留精确十进制，不先经float64重编码。**不产生建议委托价、不执行买一减10tick、不限制必须挂在买一下方。** 委托只做正数/精确档位基础校验，最终价格范围、资金、持仓与权限由柜台判断；不把正常柜台拒单视为OC进程故障，不自动改价重报。
- 返回完整market、有效期、正文摘要，`business_authorized=false`。原JSON正文以base64保存在本地approval的`meridian_snapshot`，避免序列化重排改变原字节；限32KiB、最多16个合约，选择目标唯一行。发布校验及紧邻XADD时重新核对该正文与market、行情期限。摘要与自洽核对不是Meridian签名，也不证明上游来源独立可信；调用者必须使用可信行情连接和已核对目录，不接受外部任意正文作为授权。
- 不增加`instrument.constraints.query`，不等待OC行情、不做双源比价。撤单继续不带market。原文只进入Relay本地发布审计，不加入OC命令wire；既有命令幂等、执行未知不重报、心跳和本地授权保持。

现有`relay-ctp-trade`增加`--prepare-meridian-price --meridian-snapshot-file /absolute/snapshot.json --meridian-mapping-file /absolute/mapping.json --meridian-price-tick 1`，同时沿用显式TEST账户/路由、专用数据库名称及`--target-file`参数。此模式**不访问数据库、Redis或网络、不读取凭据**；文件仅供CLI离线检查，不是日常手工行情导入流程。正式编排应直接把现有HTTP/SSE正文传给Go函数。与原生准备、登记、发送参数混用会拒绝；生产参数仍拒绝。

本轮测试使用明确标记的合成Meridian快照，不向真实流投递；覆盖夜盘、CFFEX/SHFE映射、精确价位、源混用/篡改/重复目标/过期/空盘口拒绝、策略原价保留、CLI零连接及PG发布/未知重放。临时PG使用假publisher，不冒称真实Meridian订阅或柜台报撤验收。没有切环境、启动OC、结算确认或交易操作。

验证：`go test ./...`及futures/trade CLI的`go vet`通过；最终临时PG race回归2.574秒通过，核对发布记录保留原始JSON、没有新增OC查询、重开store后不重复发布。构建及PG日志位于`outputs/recovery/ctp-meridian-price.YZRZsM/`，CLI未替换常驻服务。未执行整日在线稳定性或新的真实Redis报撤验收。

下一步仍是统一API/SDK/终端权限和可信行情接收编排，再安排真实新会话联测；OC无需为本次分流新增功能，按已约定的常驻与连接恢复工作推进。原生测评路径仍可供东吴不同源行情使用，不将生产设计更改为测评规则。

## 新版execution原生事实定价接线

Relay已完成本地`oc_test_native_facts.v1`定价路径，供`relay_test_execution.v1`命令级授权使用。它不是新增OC动作/profile/wire；继续使用已交付的`instrument.constraints.query`和原reply。OC无需再修改协议、提供逐笔审计文件或重复原则回签。下面明日安排中的“定价待接线”已由本节开发进展替代，真实柜台联测仍待当日会话和授权。

### 取证、价格与有效期

- 必须引用Relay已登记且已确认发布的事实查询command_id和已持久收件的reply receipt_id。核对原命令全部关联字段、scope、source/run_id/epoch/group、session/代次/TradingDay、目标合约、原文SHA256及真实完整末页；不从任意首条reply学习会话，不把旧快照当新查询成功。
- Meridian只提供证券代码/原生合约/交易所及目录版本映射；本路径的tick、限价、买卖一全部来自同一条OC事实回复。静态/动态是两次SDK采样，`atomic_snapshot=false`。数字字符串与附带binary64来源比对，价格档位与建议计算仍用精确有理数，不用浮点容差。
- 当前仍限定东吴TEST `4900 / 300052141`、SHFE普通存续期货、投机买开一手；校验乘数、最小/最大限价手数及交易状态。需要正的tick、上下限、买一；缺失不补0，不由IOPV/实盘报价代填。卖一若存在则校验范围、档位及不低于买一，缺失保留null。
- 显式建议为买一减10个tick与最低合法档位中的较高值；最低合法档位是上取整至tick的下限。买一恰在下限时可建议下限价，**不保证不成交**。调用方决定采用的原命令价格；检查器只拒绝，不静默改价、加量或换合约。旧`oc_test_native_lower_limit.v1`仍仅属旧模式，不自动升级。
- 静态最多300秒、动态最多5秒，分别从SDK请求started_at计龄，不从回复完成/落库/读取时刷新有效期；检查查询发布先于请求及采样顺序，未来采样拒绝。保留ActionDay、broker_trade_date和UpdateTime原值，采样新鲜不宣称撮合行情源时间与实盘同步。
- 发送前在持久attempt事务里重新读取、严格解析原回复并逐字段匹配approval.market。新版本地授权、心跳、命令时效及交易时段仍独立检查；Redis原子发布期限包含事实有效期。更晚的同目标事实查询尝试使旧结果失效，不因刷新失败退回旧成功；同命令已有冲突/隔离回复也拒绝。最近回复核对最多256条/4MiB，超过则明确不准入，不静默跳过。
- 报价准备不更新inbox状态、不ACK或补业务快照，不占报单预算。重复/未知发布仍只返回原责任，不重报。撤单独立沿原订单证据和本地cancel权限执行，不要求新报价。

### 使用现有入口

Go调用`CommandStore.PrepareTestNativePrice(ctx, scope, target, queryID, receiptID, mapping)`只读专用TEST PG，返回market、建议限价、valid_until和原始事实字段；business_authorized始终false。这里的mapping为已核对的Meridian CatalogBinding，不包含行情。

现有`relay-ctp-trade`增加显式只读模式；以下占位ID/路径必须由本次实际记录替换，不能直接作为现场命令：

```bash
relay-ctp-trade --prepare-native-price \
  --env test --broker ctp_4900 \
  --gateway ctp-dongwu-readonly-recovery-20261117 --account 300052141 \
  --native-broker 4900 --user 300052141 --investor 300052141 \
  --database relay_ctp_dongwu_20261117_test \
  --target-file /absolute/current-target.json \
  --native-query-id QUERY_COMMAND_ID --native-receipt-id REPLY_RECEIPT_ID \
  --native-mapping-file /absolute/verified-catalog-binding.json
```

该模式只读取显式`RELAY_CTP_TRADE_DATABASE_URL`，不连接Redis、不登记/发送命令，禁止混用register/publish/command-file/approval-file。默认未指定此模式时仍为原离线校验。调用方将返回的完整market放入当前命令approval，选择价格后计算原命令SHA256，再沿原发布入口发送；有效期短，现场应由Relay编排调用，不靠人工拷贝过期报价，不自动刷新或重发未知命令。

### 验证和未扩大范围

新增原生事实完整性/缺失/陈旧/错误会话、精确档位及本地引用严格解析测试；临时PG验证原始收件与来源、混淆/篡改/冲突/新查询失效、发布持久化及重启未知不重发。隔离Unix Redis完成查询发布、模拟SDK回复运输、PG收件及只读报价生成；交易发送正向用模拟publisher验证持久责任，不冒称新execution已经在线报撤。全部样例只在隔离测试使用。

本轮证据保留在`outputs/recovery/ctp-offline-20261118T224000.8QSQL8/`。全Go单测和相关vet通过；Python契约111项通过，审计复核13项通过、1项因私有材料缺失跳过。全量隔离PG首跑只有旧`TestTradeStoreMalformedAuditIntegrityAndDown`清理遗漏撤单拒绝表迁移而失败，原`result.json`及日志保留失败状态；一万订单/成交容量用例当次通过。补上测试清理顺序后，原生定价、执行授权、本地Redis联合链路与该失败用例的隔离回归全部通过（65.177秒），见`post-fix-isolated-integration.log`；没有将首轮改写为全绿，也未重跑昂贵容量用例。五个CTP CLI已构建至同目录`bin/`，不是替换常驻服务或部署上线。

没有连接业务Redis/柜台、登录/确认结算、迁移业务库、重启9092或更改生产/TEST权限。没有删除OC逐单原生校验；真实替代链路联合通过后再协调移除。API/SDK/终端统一交易权限、持续业务分发和普通生产期货准入仍是后续项。

## 11月19日R2部署联调安排

用户确认OC已部署到宿主机R2目录并完成离线检查。记录为**部署方报告就绪**，不是Relay独立验证宿主机版本、真实登录、报撤或终端采集。今晚端口拒绝连接本身不证明配置错误；本节不授权今晚登录、结算或交易，不设置自动启动/切环境任务。下文旧300秒测评和中间版本配置保留作历史，不再作为明日默认执行安排。

### 明日执行顺序

1. **部署方确认单实例和柜台可达。** 只启动R2中的固定版本；检查旧目录、Docker及其他机器是否仍运行同账户实例。Relay不能仅凭Redis心跳证明其他机器没有实例。部署方在宿主机检查前置端口，端口可达也不等于登录成功；当前连接失败不自动恢复，失败后先报告实际原因和执行责任，不反复自动重启。
2. **保持原绑定。** 路由为`test / ctp_4900 / ctp-dongwu-readonly-recovery-20261117 / 300052141`，原生BrokerID/UserID/InvestorID为`4900 / 300052141 / 300052141`。保留原group、epoch、state及历史命令；现场复核实际run_id、键/组和持久绑定，不把缺键当空路由初始化。Relay终端配置已核对为此路由，不因日期变化改gateway。
3. **取得当日真实会话。** 配置`execution.trade_date=20261119`，最终核对柜台TradingDay；记录实际版本/进程、session、连接代次、登录及执行能力。不能沿用11月18日session或ready。结算确认默认关闭，需用户明日明确授权；已有同日成功只复核，未知结果不重复，不删除once或借换目录获取授权。
4. **先接收，再查询。** Relay读取自己PG中实际reply/event owner和cursor，确认前接收器停止后显式续读；新柜台session不意味着重置运输cursor。核对新鲜心跳后登记并发必要的当日订单、持仓及目标合约事实查询，保留原始失败和完整末页。完整原生订单快照与标准订单投影分别显示；外部关联失败不伪造成标准成功，也不无条件阻断无关本地订单。
5. **由Relay授权并执行报撤。** OC心跳能力不是交易授权；Relay按当日权限和时段、目标账户/会话及新鲜柜台事实检查。先核对明确受理的订单及真实撤成回报，再推进多笔和普通错误后继续服务。最终以柜台事件、命令关联和Relay持久收件为准，不以SDK同步0或accepted回执代替成交/撤单终态。未知执行不重发，不以新ID补测绕过原责任。
6. **收尾和硬件核验分开。** 保留尾部回报，清点working、未知命令、收件位点及OC实际责任，不自动撤单/平仓或清空pending。请东吴核验SDK终端采集是否满足测评要求；系统/主板序列号可见不等于硬盘/BIOS已上报。无券商确认时单列待验，不把报撤成功写成硬件测评通过。

### Relay开盘前待办与已知边界

- 本轮只读检查：API处于TEST且healthy，Redis/database连接正常，生产独立worker未启动；终端清单是上述东吴路由。未核验宿主机端口、OC部署二进制、当日会话或当前Redis路由完整性，亦未接管PG位点；这些须现场检查。环境保持TEST，生产任务需要切换时仍由用户决定。
- **优先完成新版execution的独立原生事实定价接线及隔离回归。** 当前新授权CLI与常驻心跳解析已实现，但旧`oc_test_native_lower_limit.v1`不能自动套入新模式。11月18日测评柜台与Meridian实盘报价不一致，明日不能复用5218或用实盘价硬套测评范围。接线未通过时如实说明，不能以部署完成宣称可直接发送新版交易。
- 持续原文收件已有入口；持续业务分发、统一API/SDK/终端权限及新版部署仍有未完成项。暂时自动重连、持续容量和同进程跨TradingDay也未整体验收，但不把这些未来能力或全量外部迁移作为有人值守当日联测的额外前置。
- 资金BizType=00继续保留真实失败，不能补为1、余额0或完整产品资产；不重新进行无变化的资金复测来拖延报撤。沿用已明确的测试边界和柜台风险校验，不宣称已完成本地资金足额证明。

明早OC启动后只需回传**实际部署版本、session、连接代次、TradingDay和当前错误（若有）**；Relay从Redis独立核对心跳与查询，无需新大材料包或再做原则回签。R2绝对路径/PID由部署方记录，不要求Relay直接登录宿主机。运行期不滚动换版本，升级或故障恢复另核对责任。

## SQLite当前责任只读导出接收

接收OC实现提交a03d58a的说明：现有export_runtime_audit.py的include-journal可识别SQLite，输出当前一致性journal快照，不再要求OC重复开发此项。以下是说明复核，不是Relay运行OC导出器或独立验收其存储；本机reference暂未发现commands.sqlite.snapshot.jsonl及本轮audit-index/清单样例。下文“先补SQLite导出”的安排为此前阶段历史。

### 接受的边界

- 导出是只读取证，不是交易、迁移或恢复执行入口；不要求停OC或取得其独占账户锁，但必须使用正确所属用户、现有绝对state路径及全新输出目录。没有本轮运行导出或访问实际state的操作授权。
- 沿用审计工具，mode=ro连接后增量备份至独立临时副本，再校验/编码；不直接复制活动数据库。增量备份只在读取步骤短暂持锁，不能承诺零调度影响，此机制与[SQLite官方Online Backup API说明](https://www.sqlite.org/backup.html)一致；这里只核对机制，不据官方文档证明OC实现或10秒预算已实测。
- commands.sqlite.snapshot.jsonl首行snapshot、随后meta和六类entry；entry.document是原JSON文本，应先按解码后的UTF-8原字节校验sha256，再做业务只读关联，不重排/舍入或改写嵌套body。原未决、未确认仍保留原状态。
- journal_consistent=true仅限journal内部；cross_file_atomic_snapshot=false和business_state_validated=false必须保留。独立audit前缀与journal采集存在时间差，不用采集开始时间替代源事件时间，不将跨文件暂时缺项直接定性为丢失、成功或未执行。
- 缺失/替换/损坏/错作用域、升级不完整、额外WAL及需要写恢复的hot rollback journal保持失败，不回退旧JSON或清理故障文件。未升级旧JSON仍用原出口，不自动迁移。中断输出不当完整交付。
- 10秒备份预算、64MiB源库及当前平台验证范围仍有限；导出成功不保证后续可写、持续容量或执行就绪，也不改变Relay授权。

OC报告Ubuntu构建及7项相关CTest通过/13.27秒（含15个SQLite导出用例），原JSON4项继续通过；均为临时状态/合成记录，不标记为全CTest、真实柜台/Redis、sanitizer、物理断电或CentOS7验收。

### Relay后续核验与OC继续工作

下一次有现成导出时，只需交SHA256SUMS、audit-index.json、commands.sqlite.snapshot.jsonl及对应审计前缀，不要数据库、凭据、源码或二进制，不必另起大材料包。Relay核对清单、作用域/revision/六类数量、逐行原字节摘要、重复bucket/key及原命令/输出关联；分开报告格式一致性和业务未决，不把导出结果导回Stream、自动ACK或改写账本。该样例核验可与后续交付一起完成，不阻塞OC开发下一项。

OC继续：**按需访问/有界活跃状态、身份存储及安全保留 → 暂时连接故障的有界恢复和事实重取 → 同进程TradingDay切换**。已有按日结算记录和导出工具不重做；保留未决责任、跨重启幂等及未知执行不重报。容量契约若改变给最小差异，真实升级/断连/上线另约窗口。Relay继续统一权限、事实定价及持续业务处理，不因这项本地工具新增交易wire或要求日常人工导出。

## 完整心跳复验与SQLite阶段接收

已收到用户指定的`reference/resident_heartbeat_review_20261118/`，原字节归档至`testdata/oc_resident_heartbeat_review_20261118/`。以下为最新结论；下文此前“等待三条body”和结算记录待开发均是阶段历史，不再重复要求。

### 已独立复验的内容

两份清单的3+3项摘要全部匹配；三个独立body与外层cases[].body解码后的UTF-8字节、body_bytes、body_sha256逐项一致。文件没有重排或补字段，合计8,604字节。

| 原文 | 字节 | Relay严格解析/准入结果 |
| --- | --- | --- |
| normal_resident.body.json | 2,764 | 零时长常驻、三个能力true；只有另有Relay本地授权才通过交易发布证明检查，心跳本身不授予交易权限 |
| journal_exhausted.body.json | 2,909 | callbacks=10,000/10,000、remaining=0、汇总预警/满额一致，三个能力false，拒绝查询和交易准入 |
| runtime_latched.body.json | 2,931 | recovery_blocked、transport_recovery_clear=false、非空本机原因，三个能力false；心跳不代表恢复完成 |

新增回归直接读取三份OC原文，未修改现有运行解析规则；原文保留、旧/空授权拒绝及5秒陈旧心跳拒绝均通过。时间验证只在样例的合成业务时刻进行；没有将历史样例当当前会话或向任何Redis投递。

**此项可收口，不需再给同类心跳材料。** 生成器bc7a7c7/材料9a8c6b8使用真实主循环编码器、临时JSON journal、假SDK/IO；样例报撤调用数均0。复验不覆盖SQLite后端、真实Redis运输、柜台在线恢复或全天稳定性。

### OC报告的持久层实现进度

按本轮说明记录b1a7489：CommandJournal已有SQLite逐记录事务后端，沿原记录/回调/outbox/ACK接口；仅显式离线升级后激活，无自动迁移。Relay本轮没有运行OC代码或检查其SQLite数据库，也未取得本轮SQLite测试日志本机副本，不能把本节写成Relay独立存储验收。

- 原commands.v1.json及摘要保留；格式标识提交后旧程序拒绝写入。升级中断、文件缺失/损坏/源冲突应失败，不回退归档。不执行真实升级，不删除锁/once或仅换旧二进制回滚。
- 仍有内存全量JSON、原数量/64MiB门槛、IdentityStore JSON和无安全保留策略的限制；逐记录落盘不等于持续容量问题已解决。file_bytes仅数据库文件，不代表归档、rollback journal或磁盘空间。
- 按交易日结算记录940df39/58f1f1a记为OC报告已实现，不再要求重做；同进程真实TradingDay切换、事实重取及下一日授权仍未完成/未验收。
- OC报告52项定向首跑51通过，容量用例改为观察目标心跳后SIGTERM，7项补验通过/39.95秒；不是一次全绿，也不是全部60项、物理断电、sanitizer或CentOS7验收。
- 部署需验证目标机器SQLite版本及libsqlite3.so.0与实际构建匹配；不把开发机库版本或发行版默认库当目标部署已通过。Relay不交换/部署OC二进制。

### OC接下来直接推进

1. **先补SQLite当前责任的一致性只读导出。** 现有include-journal拒绝SQLite是正确保护；补原scope/绑定、revision、命令/dispatch、原输出及发布/ACK、未决回调的同一读取快照和摘要。不能导出旧JSON冒充当前状态，不带凭据，不要求交换数据库或源码。它是原审计工具的补齐，不新增恢复服务。
2. **继续持久层按需访问、身份存储及安全保留。** 不把SQLite增量落盘标记为该阶段全部完成；保留未决责任和跨重启去重语义。将来若移除或更改容量metric硬上限，给最小字段/数值语义差异即可，Relay当前按已交付固定上限校验，不自行猜0代表无限；无需再做原则回签。
3. **再接暂时断连的有界恢复及同进程TradingDay切换。** 与永久身份/持久冲突区别处理，重新取得必要只读事实，未知执行不重发；复用已有按日结算记录，不重复确认或自动取得下一日交易授权。

固定版本测试与升级/断连窗口另约，升级前停准确进程并保全完整state。有人值守的明确交易日TEST验证不宣称无人值守或生产就绪。Relay继续统一权限、独立事实定价及持续业务处理，本轮不因OC换本地存储新增wire或交易前置条件。

## OC常驻第一步接收与下一轮重点

已收到`reference/resident_progress_20261118/`，8项SHA256全部匹配，9文件原字节归档`testdata/oc_resident_progress_20261118/`。接收a53f446/4b8e217及容量诊断e4b7e8b/3a0f7cc的离线实现进展，不要求重复交付。原清单中的“容量诊断P1”已实现，下面早期安排保留为阶段记录。

### Relay接收变更

- 仅在明确`authorization_owner=relay / resident_execution.v1`时接受process_duration_seconds=0，表示进程无倒计时；缺失、null、负数仍拒绝。正数维持最大86400秒。检查器显式输出0，旧模式不补出0；不生成交易有效期或无限授权。
- 接入resource_usage.journal的revision、七类metric及汇总，检查整数、既定硬上限、remaining、80%预警/满额和汇总一致性。query_commands_received仅统计，不设查询次数门槛；不接未部署中间版query_commands额度对象。没有resource_usage表示未报告，不能填0或认为无限余量。
- 容量仅预警不关闭查询/交易能力，满额要求三个accepting均false；接受journal_capacity_exhausted操作原因，并要求对应满额观测。不能据计数余量声称磁盘、Redis或下一笔回调一定可写。
- 保留runtime_blocked_reason本机诊断；非空原因不能与可执行能力并存。recovery_blocked仍阻断查询/报撤，持续心跳只证明进程可留证，不代表恢复成功。仍检查陈旧心跳；不据阻断原因给任何订单补“未执行”或终态。
- 检查器显示常驻时长、原容量值和阻断原因。未修改运行环境、守护配置、收件期限、订单身份、交易授权、生产规则或业务错误枚举；不自动登录、重启、清状态或发命令。

**证据边界：** 包含文档、配置、构建和测试日志，但没有完整的新心跳body。场景日志只有session/state/stream_id摘要，不能当完整wire复验。Relay当前测试是在已接收旧心跳上按新规范构造的合成输入，不能说与OC新原编码器逐字一致。下一次OC直接补三条完整离线编码body（正常常驻、容量满额、运行期锁存）即可，不需要新大包、源码、二进制或重做原则评审；核对后才决定联合部署。

OC日志确认48项定向CTest通过/176.72秒，不写成56项全量入口、sanitizer、CentOS7或在线验收。Relay新增零时长/缺失区分、容量阈值/硬上限/汇总反例、故障锁存、旧心跳兼容及隔离Redis/临时PG检查输出与查询门禁测试。

### OC继续推进的工作

1. **P0：持续运行的持久层。** 复用现有journal/身份/outbox接口，替换有界整份JSON重写为合适的本机事务/安全保留实现，不另起恢复平台。先覆盖原子提交、断电重开、重复命令、发布后确认未知、未决回调及旧状态显式升级。压缩/保留策略不能删除幂等身份或未决责任，不能用换路由/清历史绕过上限；Relay无需参与OC本机存储内部设计。
2. **P0：可恢复连接故障。** 区分柜台或Redis暂时断连与真实身份/来源/持久化冲突。暂时断连可有界退避重连、建立新连接代次并重新取得必要只读事实；执行未知报撤永不自动重发。持久状态/来源冲突继续锁存；恢复前能力false，重新收到心跳不自动恢复Relay交易授权。给最小状态变化及正常错误分支结果，不新建授权平台。
3. **P0：跨日TradingDay和结算确认。** 按柜台真实交易日及账户保留确认请求/结果；同日成功只复核、未知不重做、下一日需明确授权，旧证据不删。不以主机自然日或进程仍存活推断可跨日交易。与前两项并行准备，未交付前仍限定明确交易日的有人值守测试。
4. **联合验收：** 上述实现通过后固定版本，进行受控TEST常驻及断连/重启测试，验证拒单/拒撤后继续、尾部回报、防重和收件一致性。真实断连试验需约定窗口，不能擅自断开运行中的交易链路。

当前定位是**常驻基础已实现，仍在有人值守TEST阶段**。不把“进程不退出”叫作自动恢复/整日稳定/生产就绪；继续保留逐单原生校验，资金BizType=00保持真实失败。Relay并行推进统一权限、独立事实定价、连续业务分发，不把账户账本、外部全面迁移或模拟柜台重新交给OC。

## Relay本地命令级授权与OC后续安排

本节是当前进展，下面保留此前交付复核。OC授权职责收敛已经接收，不要求重复开发、再做原则回签或再交整套材料。

### Relay本轮实现

现有`relay-ctp-trade`增加明确选择的本地`permission_profile=relay_test_execution.v1`，必须同时提供`execution_permission`的`submit`和`cancel`两个布尔值。它们只存在于Relay本地approval及发布审计，**不是给OC的新wire字段或第二套OC profile**。既有`assessment_id`在该模式仅用作本地授权批次标识，不与OC心跳匹配。

- 新执行心跳与旧本地approval互不替代；只有明确的新版本地权限才走新路径。授权绑定精确命令SHA256、TEST账户、目标来源/run_id/epoch/group及会话/代次/交易日，授权到期最多一分钟，不读取OC业务窗口或笔数预算。
- 报单和撤单分别检查；本地submit=false、cancel=true可以撤销已有真实本地委托，不要求新单权限或新行情。仍需已持久收件、来源/摘要/原命令关联一致、可撤状态和真实SysID；不能仅凭心跳cancel=true构造可撤订单。
- 时段由Relay按北京时间执行当前东吴TEST日间政策：09:00–10:15、10:30–11:30、13:30–15:00，右端不含；当前自然日必须等于已核对柜台交易日。不把此政策当通用SHFE夜盘或生产交易日历。
- 新报单仍保留当前CLI买开投机1手、SHFE、证券目录映射、限价档位及新鲜参考价规则；本轮没有扩大开平类型或手数。报单不再要求OC全局合约缓存，OC现有逐单原生校验仍保留。旧`oc_test_native_lower_limit.v1`特殊模式不自动迁到新版；独立原生事实与定价准入接线仍待完成，不能拿实盘报价硬套测评柜台价格范围。
- 发送前再次检查本地授权/心跳，拒绝未来或满5秒的sent_at；Redis原子追加期限取授权、心跳、行情、命令及当前交易段截止的最小值。数据库先保存attempted；已发布/未知均不重发，不因进程重启恢复一个新交易预算。新profile按原订单防重，不继承单笔assessment总额度。

**尚未完成：** 这是命令级CLI发布接线，不是API/SDK/终端统一权限中心。未实现长期授权的动态撤销/全局停止、全部发送入口整合、独立事实准入替代及连续业务分发；不可声称已有完整无人值守交易能力。本地approval文件被读取后即为该次不可变输入，修改磁盘文件不等于撤回在途发布，已到OC的命令更不因本地权限变化而取消。关闭权限后仍应持续接收并核对未知责任。

本轮仅开发/离线验证，保持TEST，不发布到共享Redis、不登录/重启OC、不确认结算、不延长11月18日交易授权。新增时段/权限/过期/混合版本单测、CLI离线测试及临时PG防重/独立撤单测试；PG正向发布使用模拟传输，不把它当新版在线报撤验收。旧路径兼容、隔离Redis拒绝旧授权及数据库回归另行覆盖。

### OC现在需要继续做什么

1. **P0：固定版本部署准备及常驻在线验收。** 使用已交付的新execution配置，保留同一路由/state/epoch/once；给出实际版本、配置预检结果、资源容量余量即可，不需重做材料包。下一次获授权交易时段与Relay一起验证多笔报撤、普通拒单/拒撤/查询失败后继续、午休只读及尾包；能力true不代替Relay授权。先等Relay事实准入/运行接线就绪，不因此现在启动或发单。
2. **P0：补齐跨交易日结算确认的最小运行办法。** 前版明确尚无完整跨日once处理。请确认新版本是否已有“按账户和柜台TradingDay保留确认请求及匹配结果”的正常入口；若没有，补该最小能力。下一日只有Relay/用户明确授权才确认，同日已成功只复核、结果未知不重做；旧日证据保留，不能删once或换目录换取授权。这是柜台必要连接操作，不是恢复OC自己的每日交易授权，也不需要建设迁移平台。
3. **P1：资源容量可观测。** journal/消息/投递等接近硬上限时给出实际数量、上限及明确停止原因，优先现有日志/诊断，确需新增心跳字段再给最小差异。不要删除历史续额度，不把资源计数当交易笔数许可；可在首轮固定版本联测后补，不作为再度推迟联调的前置条件。

重连/重启仅在清点未决责任、双方约定的窗口验证；未知执行不自动重报。BizType=00继续保留真实失败，向柜台核实，不能补1；它不是要求OC再造资金账本。外部订单全面恢复、迁移机制、自动日切交易授权和模拟柜台不列入下一轮前置任务。

### 接下来的分工

Relay继续完成独立事实的来源/时效与价格准入、权限在各入口统一及常驻业务分发。OC继续薄适配器的固定版本运行、真实回报和上述跨日结算边界。**当前适合进入受控TEST固定部署验证，不是已通过整日稳定性或可生产无人值守。** 不撤掉逐单原生校验来掩盖Relay尚未完成的替代链路。

## OC授权收敛交付接收与Relay适配

已收到`reference/execution_authority_review_20261118/`，9项SHA256匹配，10个文件原字节归档至`testdata/oc_execution_authority_review_20261118/`。接受OC业务`7d20c4b`、准备工具`59711d4`的实现交付；不再要求OC重做授权收敛。下文“常驻配置仍含旧授权”的复核针对先前材料，不是本轮实现失败。

### 本轮Relay已接通

- 严格识别`authorization_owner=relay`及`resident_execution.v1`，不再为新心跳补造assessment_id/全局合约/授权到期。保留runtime_mode原名；拒绝新标记混入旧profile/时段字段，旧样例保持原校验，不忽略旧false。
- 接受两条实际离线编码：未确认结算可查询；无行情缓存、无持仓投影且标准/原生范围明确时可报告OC执行能力。累计报撤次数仅审计，不拿它推断授权或可撤目标。必要登录/结算/原生编号证据/来源/未决责任及镜像一致性仍校验。
- 新只读查询不依赖OC业务时段，显式false仍阻断，保持会话/代次、Redis绑定及5秒心跳时效。隔离Redis/PG验证登记后发布一笔、重放不增命令；检查输出分别显示authorization_owner和进程存活秒数，不伪造旧授权窗口。
- 过期命令真实离线样例进入共享账本处理，保存失败回执/原文，不生成订单拒单/撤单终态。5秒sent_at及15秒准备期是OC执行有效期，不是交易授权，不新增TTL字段，也不据零调用失败自动重报。

**未完成的边界：** 新心跳解析不自动升级旧交易发布器。本轮显式拒绝新版执行心跳进入旧assessment发布路径，隔离测试交易流新增0、交易发布记录0；这不是“新授权模式允许下单/独立撤单已验收”。Relay本地单一权限及命令发送接线、独立撤单授权仍待完成，API/SDK/终端不能宣称已开放新版CTP交易。旧路径保留历史和兼容，不将其OC窗口扩成新版授权。

验证：全Go测试、相关vet通过；实际两心跳/18项反例/四时点及隔离Redis/PG race通过，既有23组本机联调演练通过。首次新增集成用例复用了合成消息ID并给检查器传入过长context，修正测试身份/期限后专项通过，未放宽运行校验。未部署、迁移业务库、切环境、写共享Redis或发柜台命令。

OC测试口径：53项首跑51通过，资产权限用原权限单独补验、准备工具修正后重跑通过，不表述为一次全绿；无在线/全天稳定性或本轮sanitizer结论。资源硬上限不等于已具备接近容量预警，无法写失败回执时仍可能执行未知。

**下一步由Relay负责：** 将本地授权与执行能力分离的交易发布路径接通，统一各发送入口，分别验证禁止报单零发布、独立允许撤单、过期/撤销权限和未知不重发；保留身份/行情准入。OC只需固定本版及新execution配置，保留原状态，等待双方接线完成后的联合部署窗口；无需再提交大材料包或原则回签。旧配置不能直接运行新OC，也不因此删除journal/once。逐单原生行情检查待Relay独立事实准入替代后再移除。

## 交易授权唯一归属Relay

用户最新明确：交易授权由Relay统一管理，OC不再维护第二套交易授权。此项覆盖下文早期测评阶段关于OC独立授权窗口、permission profile及报撤预算的目标设计；历史配置和验收记录仍保留，不表示已经完成代码切换。

### 本次常驻配置说明的复核

用户先前转交《CTP TEST 常驻配置》时，**常驻及可靠执行部分可保留，交易授权部分仍是旧测评设计**。此处为当时文字复核；后续7d20c4b/59711d4已交付并核验，现状以顶部为准，不要求OC重复修改。

| 文档项目 | 处理 |
| --- | --- |
| 固定版本/SDK、单账户单进程、TEST隔离、原路由/state/epoch保留 | 保留，不换路由或清历史获取测试次数 |
| process_duration_seconds、SIGTERM、查询和尾部回报持续接收 | 保留，属于运维生命周期，不决定交易许可 |
| permission_profile=test_day_relay.v1、starts_at/expires_at、午休/到期由OC关报撤 | 从OC业务授权判断中移除；交易时段和权限由Relay统一决定，不是把日期改长或额度改大 |
| assessment_trade_window_closed拒绝尚未dispatch的命令 | 移除由OC自有窗口触发的分支；保留按Relay命令明确有效期拒绝过期命令，仍须持久失败、关联原命令、无SDK调用才可如此报告；已dispatch/结果未知不得伪装未执行 |
| max_commands=1000、journal累计2000条及查询刷新次数 | 可保留为明确的资源/流控上限，不当报撤授权预算；接近上限可观测，耗尽报告容量原因，不删除历史续额度，不宣称无限常驻 |
| 当前仅实现特定账户/SDK/动作、原生结构校验 | 如实保留能力边界；取消授权白名单不意味着已实现所有交易类型或生产支持 |
| 逐单原生检查 | 按原计划待Relay独立事实准入接通后移除，不与授权窗口精简混成同一项 |
| 结算once、BizType=00失败、未知执行不重发、普通查询/命令失败后继续 | 保留真实状态和证据，不因简化授权补造成功或重复副作用 |

**给OC的下一步：** 直接修改现有运行路径，去掉独立业务窗口/profile/报撤授权预算；`accepting_*`只表达执行能力，窗口外也可能为true，是否允许发送由Relay决定。只需回实际版本、最小配置及心跳语义差异，说明过期命令/容量耗尽分别如何表达；无需新的大材料包或一轮原则评审。Relay同时移除对应旧测评依赖。当前不依据该示例日期启动进程、授权交易或把旧false强行当true。

### OC需要做的减法

- 移除业务运行中独立的测评授权窗口、assessment/day授权profile、合约/方向/笔数授权白名单，以及因这些本地授权到期/预算耗尽而拒绝Relay命令的逻辑。历史计数可以保留为审计，不再作为第二份授权。
- 进程启动/关停由运维管理，进程存活不等于可交易；不因Relay关闭报单权限而停止查询或回报。正常部署可区分连接类型和程序已实现能力，但不另设需人工同步开关的账户交易许可。
- 心跳中的查询/报单/撤单能力表示真实执行可用性：连接/登录、柜台结算状态、必要编号资源、实际支持的SDK动作及可靠持久化等。不得把业务授权时段/笔数混入可用性；保留分别报告及真实不可执行原因。字段如何精简由双方按最小差异接线，不新建授权中心或签批协议。
- 保留环境/账户/路由校验、可信命令来源、必需字段与SDK编码校验、幂等、柜台流控、命令有效期及执行未知不重发。这些是正确执行Relay命令的必要约束，不是独立业务授权。过期排队命令不能因为OC没有授权窗口就无限期执行。
- 柜台真实拒单/拒撤、未登录或结算未确认仍如实返回，不能伪造ready。OC没有自主报撤权；结算确认的业务决定同样来自Relay/用户，OC负责执行及保留真实结果，不因取消双重授权就重复确认或自行补单。

### Relay承担的控制

环境、产品/账户权限、下单与撤单分别授权、交易时段、数量/金额/次数限制、价格与行情时效、策略风控、授权失效及人工停止，统一在Relay登记和发送入口实施。查询/收件不被报单权限关闭连带停掉；关闭新单是否仍允许撤单由Relay明确控制。

所有API、SDK、终端和CLI发送路径须使用同一有效授权口径；Redis命令写权限只交给受控发布入口，不以任意XADD绕过Relay。用户授权不等于进程重启后自动恢复许可。已发送但结果未知的命令不能因关闭权限就视为取消，仍须收件核对；已到OC的命令不能承诺被本地关闭开关瞬时撤回，不为此建设另一套OC授权服务。

### 实施顺序

1. OC在现有主程序移除上述重复业务授权，保留执行约束与审计；返回最小配置/心跳语义差异及普通拒绝后继续服务的结果，不必再提供大材料包或新原则回签。
2. Relay同步收敛`trade_publish_redis.go`、`heartbeat_assessment.go`及`heartbeat_lifecycle.go`中的旧OC测评窗口/profile/次数依赖，由Relay本地授权独立决定；保留新鲜执行状态、真实身份和源绑定核验。当前尚未修改这些运行判断，不能直接忽略旧OC的false来声称已经取消双层控制。
3. 联合验证Relay关闭时零新报单发布、仅撤单权限可独立保留、OC普通拒绝不退出、旧消息不重复执行；通过后退出旧测评配置要求。旧版本兼容不新增长期第二套业务授权。

本轮仅明确职责和实施顺序，未放开任何当日交易权限、切环境、部署或启动OC。独立事实价格准入和持续业务分发仍由Relay推进，不将这些工作重新推回OC。

## Relay常驻原文收件进展

### 双路同进程收件（11月19日增量）

现有`relay-ctp-replies`增加`--stream-role both`，无需两份进程分别维护reply/event。复用原单流收件器、源绑定、原文校验和PG原子位点，不增加OC动作、数据库表或业务授权。两路独立读取/位点，输出按行串行写JSON；任一路错误或达到预算，取消另一条并等待两条最终报告后退出。来源/epoch/组、位点原文变化仍拒绝，不为继续运行自动重建或重发。

沿用明确的TEST scope、数据库、deployment及target参数。凭据仍仅从`RELAY_CTP_REPLY_DATABASE_URL`、`RELAY_CTP_REPLY_REDIS_URL`取得，不写命令行。首次两路均未登记时的`checkpoints.json`为：

```json
{"reply":{"owner":"","cursor":"0-0"},"event":{"owner":"","cursor":"0-0"}}
```

仅追加以下参数为**离线预检**，不会读凭据或联网：

```text
--stream-role both --follow --duration 9h --checkpoints-file /absolute/checkpoints.json
```

实际收件另需`--capture --persist-test-replies --persist-test-events`三项同时指定。只给一路写许可拒绝；每路`max-records`上限50,000、既有累计容量不变，不因合并进程无限增长。窗口最长24小时，不由登录/结算/交易授权决定收件期限；接收尾包不授予报撤权限。

续读前先停止原有两路收件器，以同scope和target执行`--stream-role both --status`（不带follow/capture）只读查询PG，取输出`checkpoints`对象作为新的输入文件，并显式加`--confirm-stopped`。允许一路已经登记而另一路仍未产生流；不可把已登记一侧恢复为0位点。两路预核对失败不会先接管另一侧；预核对后的竞争仍由各路原CAS拒绝，双路接管不是跨流原子事务，失败后重新读PG而不是复用旧文件。输入文件和进度日志不是权威位点，不自动覆盖或猜测。

正常到期/SIGTERM返回0只表示原文采集结束；存储/输出/来源错误或满额仍非零，即使同时收到取消也不隐藏错误。返回前等待两路停止，但日志或数据库故障时可能无法确认最终位点，仍需查PG。此入口不做query review、业务投影、OC ACK、交易或自动重启。`pending`仍表示原文责任，不为了清零冒充delivered。原单流模式不变。

**部署边界：** 本轮仅源码与隔离回归，未启动共享TEST收件器、未迁移/重启业务库或服务、未改权限。上线前仍需接收件故障到Relay停发状态、持续业务分发与运维展示；不能只因双路进程存在就放开交易。OC无需新协议或材料，保持原reply/event输出即可。

隔离验证使用本机Unix socket Redis 8.0.2和临时PostgreSQL，原收件/新增双路race回归20.342秒通过，包含实际编译CLI后的双路采集、数据库位点查询、拒绝隐式接管、显式续读和原文不重复；原命令流始终空、4条原文仍pending。单路丢失使两路退出、错误与取消同时发生不吞错误也通过。首次本机Redis因缺动态库未启动，补显式测试库路径后重跑通过，不属于业务Redis故障；未访问共享Redis或真实柜台。

现有`relay-ctp-replies --capture --follow`已支持`reply/event`常驻原文收件，无需OC修改wire或再交材料。默认离线检查，显式TEST身份、专用数据库、target及角色写许可后才连接；最长24小时，空闲退避继续等待，不因交易窗口结束停收。首次未产生输出流只等待，不创建Redis键/组或PG owner。

- 每轮核对run_id、epoch及对应命令组；原文/摘要和位点原子保存。读取前后核对位点的Redis原文和PG摘要，配合XINFO拒绝可见的删除/改写/丢失，不宣称所有历史都完整或共享Redis持久性已验。
- 重启须先停止旧进程，再明确owner/cursor接管，陈旧owner拒绝。已接收过的流缺失不能当首次空流等待。SIGINT/SIGTERM或到期保留位点；错误非零退出，不自动重启、清流、发命令或ACK。
- 输出逐批/空闲及最终checkpoint、停止原因，时间东八区。`checkpoint_verified`只证明PG位点，`business_authorized=false`。停止后或新会话原文仍可留存，但pending不是业务成功；不自动确认查询、入账或授权交易。
- 本轮最多50,000条；单流累计50,000条/64MiB限制仍在，重启不清零。达到容量应停查，不删证据/换路由绕过。单次review/业务consumer仍限5分钟，不能同流并行夺owner，持续业务分发另行接线。

### 运行与续读

沿用已核对的scope、`--database`、`--deployment-id`、`--target-file`，按角色分别增加以下参数（两条独立进程，不是组合参数）：

```text
--capture --persist-test-replies --follow --duration 9h --max-records 50000
--stream-role event --capture --persist-test-events --follow --duration 9h --max-records 50000
```

这是用法，不是新启动/交易授权。凭据沿用`RELAY_CTP_REPLY_DATABASE_URL`和`RELAY_CTP_REPLY_REDIS_URL`，不写命令行。follow拒绝receive-reviewed、max-pages；不带capture/写许可仍离线检查。恢复时停止旧进程，用同角色`--status`读取PG位点，保留原target/来源，追加`--previous-owner <owner> --cursor <cursor> --confirm-stopped`。原始收件可以跨OC会话留证，不意味着原target可以发送新会话查询。

正常到期/取消退出0仅指采集按计划结束；预算/错误非零。最后输出丢失时查PG status，不猜位点或从0开始。没有安装自启动、迁移在线库、部署/切环境或发送柜台命令。

验证使用本机Unix socket Redis和临时PG：懒创建、空闲后尾包、两角色续读、防旧owner、来源/组/epoch变化、位点改写、数据库事务失败、输出失败、取消收尾，并联合既有存储/OOM/AOF/收件回归。统一`scripts/test-ctp-offline.sh`已纳入新用例；共享TEST/真实柜台未参与。

本轮`go test ./...`、futures及replies CLI的vet/build通过；临时PG race的原文收件/存储组16.395秒通过，新常驻与既有23组本机联调演练54.654秒通过（均为离线合成输入，不是实际柜台成交）。没有执行整套离线脚本的全PG长测；新增分组及涉及的旧链路已实际运行，临时服务退出清理。

**下一步：** OC固定已交付版本准备常驻TEST，无需新增协议；Relay继续衔接持续业务分发、独立事实价格准入、拒撤展示及人工新尝试预算。随后约定实际交易日联测，不将本轮离线通过称为全天稳定或生产就绪。

## 事实调度与常驻增量复核

已收到`reference/query_runtime_review_20261118/`，10项SHA256全部匹配，原字节归档至`testdata/oc_query_runtime_review_20261118/`。OC业务基线`f0f0477`（事实调度`ffde36b`、常驻配置`beeb778`），测试修订`62011e2`。接受这轮实现交付；不要求OC重复实现这三项或再做原则回签。以下是当前执行状态，后文早期候选阶段的验收记录不代表仍未交付。

### Relay已完成

- 9个实际离线事实输出逐条原body/SHA核验并通过解析、登记、发布记录、请求绑定和PG收件回归。完整/缺值/附带期权得到单合约事实；合约或限价失败/超时、错目标、断连保持失败，不产生成功快照。输出原文不改，模拟调用数不是实际柜台执行证据。
- `query_evidence.instrument/depth=null`表示该阶段未执行，仅失败回复允许；两者均null也可保留失败，不补SDK ID、返回0或假末页。缺字段不是null，成功回复仍必须有两段完整证据；有depth但无instrument拒绝。
- TEST `instrument.constraints.query`已开放现有显式查询发布器，不再以“OC调度未交付”拒绝。仍要求原命令登记、当前来源/run_id/epoch/group/会话/代次及新鲜查询心跳，原样一次发布；结果未知不重发。生产、交易流、别名命令和错合约不随之开放。
- `relay-ctp-replies --receive-reviewed`的本地review上下文支持`Constraints: {"symbol":"rb2701","exchange":"SHFE"}`，绑定已发布命令；该动作`Ticket=""`、`SDKRequestID=null`，不把两段SDK查询压成一个请求。沿用现有显式target/review/evidence及5分钟单次采集预算，不发明新wire。
- day模式有显式`accepting_query_commands=true`时，盘前/午休/授权结束后允许只读查询；保留会话、恢复状态、来源与5秒心跳时效。无新能力字段的旧版本沿旧查询时段；报单/撤单仍受原授权和上期所时段约束，查询true不等于可交易。
- 六组本地命令失败样例完成共享账本回归，修复Relay将`order_state_changed=false`的CTP TEST失败reply误投影为拒单终态的问题。原失败/错误与命令关联保留，不生成订单/成交终态；拒撤仍走独立尝试，不自动重试。华鑫及生产处理不变。

验证：`go test ./...`、相关vet通过；隔离PG race覆盖9场景、同命令一次发布、未知不重发、错合约review拒绝、原文落库、重启不恢复准入，并回归旧发布/查询/拒撤/多笔报撤逻辑。未运行共享Redis或真实柜台联测。没有把合成样例投到真实路由；本轮未部署、未迁移在线数据库、未切环境或重启OC。

### 下一轮直接执行

**可以进入固定版本TEST独立部署和常驻联调准备，不再等候选协议讨论。不能据离线通过宣布完整交易日稳定性或生产可用。**

1. OC固定本次实现及配套SDK，按已交付`TEST_RESIDENT_GUIDE.md`准备原路由/epoch/state的常驻配置；不需再交大材料包，启动前只回实际版本、配置时限、来源与会话。真实启动/结算/报撤另按当日授权，不能复用11月18日已结束的窗口。跨日once尚未自动化，不删除旧文件换取授权。
2. Relay已补常驻原文接收运行入口，见顶部；继续衔接持续业务分发。单次review/业务consumer仍限5分钟，不把原文收件称为整日业务入账服务。
3. 获授权窗口先用现有登记/发布/接收链路取一份真实独立事实，核对两段采样，再接入Relay现有精确价格/档位/上下限及时效准入。**替代准入尚未完成，双方当前逐单原生检查暂不删除。**
4. 拒撤页面/API/SDK、成功撤单汇总及明确拒撤后的人工新尝试预算继续由Relay完成。OC保持普通拒绝后继续服务；执行未知仍不重报，不为了重复测试换路由或清状态。

这轮不要求OC新增模拟、恢复或外部订单迁移平台。资金BizType=00及完整经济范围仍保留未验边界，不阻塞上述只读准备，也不把它当余额0。

## 拒撤持久接线进展

Relay本轮已将`order.cancel.event / order.cancel.rejected`从独立解码接入现有Stream分发、事件收件、消费循环及独立拒撤结果表，未修改OC wire。只作用于TEST本地撤单，普通生产CTP准入不随之开放。

- 以原始撤单message_id关联本地登记，核对账户/路由、目标订单/日期、已确认发布的会话/代次，以及Stream来源。别名origin、错账户/会话/代次、不同Redis来源均不当作已核实拒撤。
- 原命令未登记、发布仍未知或尚无发布记录时，原始回报保持待核对。不能用一条拒撤事件自动把publication从attempted修成published，也不能自动释放预算；后续独立核对完成后可重新处理原收件。
- 原文仍存现有inbox，独立结果存`futures_cancel_rejections`，提供`EventStore.CancelRejection`读取状态、原生错误码/hex、文本和源时间。不写订单/成交账本，不把原订单改成rejected或cancelled。
- 事件处理状态`applied`只代表“拒撤事实已落库”，对应撤单结果仍为`rejected`，不是撤单成功。返回`retry_safe=false`、`reconciliation_required=true`、`order_state_changed=false`。
- 同文重放不重复入账；同一撤单出现不同拒撤原文，或原消息/Stream身份变更，保留原文并标conflict，旧消息重放不能清除冲突。数据库写入失败事务回滚，原收件可继续处理。

新增迁移`000047_futures_cancel_rejections`仅在临时PG测试，**业务库及独立CTP验收库尚未迁移，在线服务尚未重启**。部署新版前按正常迁移流程更新实际接收器所用数据库；不删旧回报或旧发布记录。全Go/vet及隔离PG race通过，覆盖拒撤持久性/并发/冲突/未知发布/错源/分发续读，同时回归原订单成交处理、四查询存储、迁移回滚与原报撤预算。

仍未完成：拒撤在页面/API/SDK中的展示、明确拒撤后人工新身份再撤的预算与新鲜状态检查、成功撤单与所有尝试的统一汇总，以及在线真实拒撤验收。本轮没有修改一次撤单预算，也没有允许自动重撤。后续按顶部部署与接线清单推进，不需重新回签拒撤字段。

## 独立部署阶段评估与下一步

**结论：可以转入固定版本的TEST独立部署集成测试，不必继续做临时300秒单笔测评；尚不能宣布全功能稳定、无人值守策略交易或生产可用。** 独立部署指OC是独立进程并由运维管理，不是让OC自行生成报撤或模拟撮合。完整交易仍走Relay命令链路。

已有真实证据：11月18日东吴TEST登录、结算确认及rb2701买开1手/同单撤成，OrderSysID39429、0成交；两命令与回报已核对。这证明基本通路成立，不证明新3aaccfa增量已经部署或经过整日运行。16:20本机检查Relay仍TEST/ok，只证明Relay服务健康，不能替代远端OC新版本状态。

| 层级 | 当前判断 | 尚缺项 |
| --- | --- | --- |
| 独立打包/配置/部署准备 | 可以开始 | 固定OC/配套SDK版本、持久配置/状态目录、单账户单进程、启动日志与停止方式；不交换二进制 |
| TEST交易时段常驻只读集成 | 可作为下一轮目标，先联合升级兼容版本 | OC提供实际启动模式/心跳版本，Relay发布对应接收器；只读采样完整/失败如实表达，不因无关外部回报退出 |
| 常驻期间受控多笔报撤 | 基本链路已有实测，拒撤持久处理已离线接通，增量尚需联测 | 拒撤显示/人工新尝试预算、独立事实在线接线及常驻持续收件；仍使用有效当日授权，不复用过期窗口 |
| 无人值守策略/生产 | 暂不具备验收结论 | 完整交易日稳定性、重连/重启后不重报、错误分支、资金范围和普通运行准入、API/SDK/终端交易闭环 |

### OC三项实现交付状态

1. 独立事实调度已交付，9个离线运行场景通过Relay复核；真实柜台采样待联测。
2. TEST常驻配置说明已交付，进程最长86400秒、命令及历史journal容量仍有限；进程存活与报撤授权分开。完整交易日持续运行待验证。
3. 单命令失败后继续已交付六组离线输出；新普通失败不改订单终态。真实拒单/拒撤后的继续服务待验证，事实准入替代通过后才去掉逐单隐式查询。

OC不需要等待Relay完成绩效、外部订单恢复、普通网页期货交易入口或最终资金BizType语义才准备部署；资金查询失败也不得变成余额0或全账户资金已核验。无人值守策略运行仍需完整资金/持仓与风险边界。

### Relay负责收口的工作

- 事实动作已接本地登记、显式TEST发布及review收件，复用PG原文/单合约快照；真实端到端验收和常驻接收部署未完成。
- 下一步取得真实事实并替换价格准入依赖。只读结果是采样，不是交易许可；历史快照不能直接当新鲜行情。
- 独立拒撤持久分发和结果已接通，继续接页面/API/SDK及明确拒撤后的人工新尝试。成功撤单汇总和重撤预算未完成，不能以此开放自动重撤。
- 联合升级兼容接收器并保持持续收件。当前源码通过不等于9092或独立CLI已经更新，本轮未重启在线服务。

### 稳定性测试的收口标准

建议至少覆盖一个完整日间交易日（含午休、收盘与尾部回报），固定路由/版本，不为每次测试更换gateway。重复只读查询、合法报撤及普通业务拒绝之后均能继续处理；核对命令关联、真实终态、落库、重复投递不重复计数，记录实际延迟和积压，不仅看进程存活。

在无未决交易的明确测试窗口做一次受控重启；自然断连或另行安排的TEST断连验证不自动重报、不误复用旧会话。Redis保留当前noeviction/AOF边界，确认部署配置和挂载持久化，不在业务实例做破坏性OOM/重启演练。旧历史缺键不重建冒充恢复。

上述是部署计划，不是本轮启动/登录/交易操作。当前保持TEST；今天15:00交易窗口已结束，不因本评估新增报撤或替OC启动进程。

## 事实查询本地链路增量

本轮新增`InstrumentConstraints`快照，复用`CommandStore`、`QueryBatch`、`QueryStore`的事务及原文审计：

- 新动作仅在TEST解析，仍拒绝production及`cmd.trade`；payload严格为原候选五字段，不新增主数据代码标准。幂等意图在原公共11段之后依次追加原生`symbol`、`exchange`，同幂等键换合约判冲突。原7动作指纹不变。
- 以已登记命令和预期账户/会话/代次/交易日/合约绑定结果。该动作有两个SDK请求，不在本地上下文虚构单个ticket或SDKRequestID；两段原生请求号、同步结果、末页、排除附带行及采样时间原样保存在回复审计。它们是OC报告事实，不声称Relay独立抓取SDK。
- 严格区分完成、缺末页失败和完成但缺数值；不允许同前缀期权/多个精确目标进入单合约快照。保留binary64审计及十进制字段，null与不可用字段清单一致，采集时间与两段完成时间对应。
- 快照head额外按合约/交易所隔离；旧四查询的scope编码不变。重启可以读取历史，但不自动恢复当前准入；重复收件不重复生成快照，原始失败也保留。
- 完整采样不是交易准入，暂未接入价格发布器。当前`Current`历史回退语义也不能用来绕过失败刷新或时效检查。

OC候选`complete_exact_target`请求按现有共享身份（ctp_fixture / fixture-gw / 990000000001，原生9999 / FIXTURE_INV / FIXTURE_USER）派生的Relay本地幂等指纹：

```text
ctp.intent.v1/4:test11:ctp_fixture12:99000000000110:fixture-gw4:999911:FIXTURE_INV12:FIXTURE_USER15:relay.stream.v17:futures14:ctp.f0.draft.228:instrument.constraints.query6:rb27014:SHFE
SHA256: 43a15b367f8f304a85491349f62ed53be43cebdc034bf399ee2b525102b58b03
```

这只是共享合成样例的编码对照，不是在线命令或OC已独立复验的声明。OC接调度时按相同顺序绑定目标，避免同幂等键换合约误重放；不需要新增wire字段或再做原则评审。

验证：全Go测试、futures/查询/收件/交易CLI vet通过；独立临时PG race覆盖新三组样例、20个反例、目标冲突、原文/快照持久性、重复收件、重启读取及在线发布零调用，并联合回归原命令登记、四查询绑定/存储和发布未知不重发。临时库已清理，未修改业务库、Redis或远端进程。测试在`internal/futures/instrument_constraints_test.go`。

## 本轮增量接收与直接执行结论

已收到OC实现基线`3aaccfa`的说明（含`d5ae797/4dac661/cabfd2f`），以及`reference/responsibility_review_20261118/`实际材料。7份文件SHA256全部匹配，原字节归档至`testdata/oc_responsibility_review_20261118/`。以下区分Relay独立解析回归、OC自述离线验证及尚未部署的功能，不将合成材料当真实柜台证据。

### 本轮材料核验与接线结果

- 3条新心跳通过Relay解析；新增`accepting_query_commands`上下镜像、`operation_reasons`与`query_execution`一致性检查。明确false优先于旧版推导；旧版未提供字段保持原路径。查询可以先于订单投影就绪，但仍校验当前会话、代次、来源、时效及关闭状态，不变成交易许可。
- 新`order_snapshot_scope=relay_standard_projection`与既有`full_native_current_session`分别核验，不能把原生快照成功当标准订单页成功。运维/终端后端视图增加独立operations信息；本轮没有重启在线服务或宣布页面已发布。
- 两类拒绝样例通过：报单拒绝沿既有订单解析，`submitted_at=null`保持原样；拒撤独立`DecodeCancelRejection`及持久结果接线已完成，绑定可信原撤单命令、账户/路由、订单、交易日、会话及代次，保留原文、错误hex、`retry_safe=false`及`reconciliation_required=true`。这是离线验证的接线，不是线上验收；不改原订单、不自动释放撤单预算。
- 3组早期独立事实候选已核验，后续运行输出及发布器适配见顶部；静态/动态采样非原子，缺上限/买卖一不能补零或当可交易。
- 样例时间是合成输入：心跳业务时间为11月17日，部分约束采集时间为11月18日。解析历史原文不等于当前报价可用；没有把这些样例投到真实Redis，也不以它们放行交易。

验证：`go test ./...`、新增职责样例及相关心跳专项race、futures及查询/交易/检查CLI的vet通过；独立临时PG的价格拒绝零发布、多笔订单各自撤单、撤单必须关联已收原订单三组race通过。临时PG已清理，未接业务Redis/PG、未改OC/环境/权限。测试入口为`internal/futures/responsibility_review_test.go`。

**早期候选约定现已由顶部运行材料接续，不再要求OC重复接调度。** 动作`instrument.constraints.query`、`result_type=instrument_constraints`沿用`cmd.query -> reply`、原路由和现有主程序；请求使用已约定的账户/产品/schema及原生symbol/exchange。静态/动态事实、两段查询证据及未执行阶段null以实际材料复核，双方替代准入通过前不移除逐单原生检查。

接线保留以下口径：

- 一个Relay查询关联两次SDK采样，分别记录请求ID及真实完成状态，`atomic_snapshot=false`；不能把一段成功当成整体完成。
- 完整且唯一目标允许返回事实缺值，但数值缺失/哨兵保持null，Relay据此拒绝需要该事实的交易；未完成/错目标/多目标仍不能成功。原binary64字节留作审计，十进制wire沿已有约定，不擅自改用浮点价格。
- 查询完成采集时间与柜台报价源时间分开；新查询读到旧报价不等于新行情。交易日来自登录查询上下文，不从空合约字段补造。
- 原生symbol保持大小写；Meridian的security_id、目录映射和名称仍由Relay对齐。该查询不建立另一套证券主数据，TEST限价不得标为Meridian实盘行情。

**Relay后续接线及保留边界：**

1. 新心跳解析已完成，查询/报单/撤单分开；尚未替换普通交易运行入口。当前day交易发布仍要求原有原生快照及逐单检查，不因解析了标准投影scope就扩大交易准入。
2. 独立拒撤解析、持久分发和结果已完成；还需接页面/API/SDK、人工新尝试预算及成功撤单汇总。没有塞进订单/成交投影器，也不把拒撤当订单rejected或cancelled。
3. 现有day心跳计数及每原始订单一次撤单预算不支持“明确拒撤后人工新身份再撤”。按实际拒撤样例改为逐次尝试核对；未知尝试仍阻断重试，不能简单放松次数比较或删除旧预算。
4. 事实动作已纳入Relay显式TEST登记/发布/review收件；真实端到端和常驻部署仍待，未经当前来源/会话/权限核验不能发送。

**OC下一步顺序：** 固定已交付版本并准备常驻部署，进入约定TEST窗口实测；在Relay替代路径通过后删除逐单隐式行情查询及缓存驱动报单门禁。无需重新做50条外部回放迁移，也不新增模拟服务。

普通命令错误能可靠归属原命令时，回持久失败并继续；坏信封无法安全确定账户/原命令时保留隔离原文，不编造合法意图或任意ACK。存储/身份/未知执行仍按真实影响范围关闭写入口。SDK同步返回按指定API的已核实语义表达，不能仅凭负数或失败receipt推导自动重报安全。

OC报告业务链无自主模拟撮合、测试替身未进入主程序，发布构建只生成业务入口；接受其职责范围说明，不再要求删除测试或建设新证明平台。普通生产CTP入口、查询调度及新错误分支的在线验收仍未完成。

三份JSON及摘要清单已收到，无需重复提供。当前TEST、无新增交易窗口，保持现有协议运行直到双方适配完成。

用户已确认：OC收敛为可靠的柜台适配与执行程序，Relay承担行情准入、账户账本和业务核对。请直接按以下优先级修改现有主程序，不再建设临时测评程序或外部回放迁移平台。

## 补充边界：不开发模拟柜台

用户进一步明确：OC只对接真实券商/期货柜台及其官方测试环境，不承担自建模拟柜台、撮合引擎、模拟资金持仓、收益计算或模拟结算。历史行情驱动的撮合属于回测引擎，既不放在OC，也不转移到Relay。

现有交付材料中的“模拟SDK/假SPI”属于离线测试替身：例如`oc_ctp_postclose_review_20261117/README.md`说明在临时副本注入回调，查询行和末页为测试构造，不连接真实柜台；只读复核材料也标记`synthetic_only=true/real_sdk_calls=false`。这些材料不能证明OC已有独立模拟柜台，也不能作为真实交易验收结果。

处理要求：

- 保留小规模单元测试替身，用于编码、回调转换、重复命令和错误处理回归；不必为做减法删除有价值的测试。
- 测试替身仅存在于测试入口，不进入业务启动路径，不连接真实账户路由，不作为部署前必须运行的模拟交易服务。
- 若已有自主撮合、模拟余额/持仓或结算模块，停止扩展，先列明实际模块及调用位置，解除业务依赖后退出发布范围；不要删除真实审计或把未决命令清空。
- 生产与测试均使用同一套柜台适配逻辑，按配置选择真实柜台地址及SDK模式。测试差异不得演变成另一套交易业务系统。
- 交付只需说明现有“模拟”内容是测试替身还是业务模块、是否进入部署入口。不要因此新增模拟平台、自证平台或一轮大材料包。

今天已完成东吴TEST真实登录、一笔买开和同单撤成，柜台委托号39429、成交0。接下来消除阻碍正常运行的耦合，不重复证明这一笔。当前服务在TEST，但本日15:00交易授权已结束；本清单授权开发，不构成新的登录、结算确认或报撤窗口。

## 一、双方职责

| 内容 | OC | Relay |
| --- | --- | --- |
| 柜台会话 | 认证、登录、重连状态、原生交易日、显式授权结算确认 | 环境/账户选择、操作授权、交易时段准入 |
| 命令 | 必需字段、原生账户身份、SDK编码及范围、幂等、调用及流控 | 参数/产品适用性、数量、价格档位、涨跌停、行情时效、策略限制 |
| 行情 | 按需提供柜台实际合约/限价查询事实，标明来源和时间 | 主数据/证券标识以Meridian为准；选用合适行情来源并持久保存准入依据 |
| 报撤结果 | 保留同步返回、错误回调、真实订单/成交、命令关联；可靠投递 | 状态归并、回执与终态区分、当前风险集合、页面/API/SDK |
| 外部回报 | 尽可能标准化；不能转换时保留原文并报告异常 | 关联、去重、待关联隔离、跨日成本、对账和清算 |
| 查询 | 保留完整分页、原始行、错误/空/不完整/完成的区别 | 消费完整结果并构建业务快照；不能用旧快照冒充本次查询 |

基本保护不删除：环境和账户隔离、必要身份校验、幂等、可恢复的发布/ACK责任、执行未知不自动重报。必要的OrderRef分配/冲突检查仍属OC执行职责，不要求OC先建完整外部订单账本。

## 二、OC先做的三项修改

### P0 命令失败不退出进程

普通参数、价格越界、证券不可用及柜台业务拒绝只影响相应命令。返回现有协议允许的失败回执/拒绝事件和原始错误，保留关联，随后继续处理其他命令；不要统一转成runtime_failed/stopping。

同步受理或执行结果未知不能伪造成“未执行”的失败，也不能自动重新报撤。来源冲突、账户身份不符、持久化失败等影响可靠执行的问题仍应关闭相应写入口，明确范围；这与普通业务拒单不同。

无关外部订单缺SysID或无法关联时，保留原文和异常，不使本地订单链路退出。原生查询完整但标准转换失败仍保持失败/不完整，不能假装标准页成功。暂缓legacy-links、旧回放释放等机制；不得以删除旧证据或清空pending实现减法。

### P0 连接就绪不再受行情缓存控制

目标是将连接/执行能力与价格准入分开：新单入口报告当前连接、身份、授权和本地执行能力，不能仅因行情缓存过期就禁止接收用于推进的正常请求。撤单不依赖行情刷新。

删除逐笔报单前隐式发合约/限价查询的长期设计，改为Relay在提交前取得所需事实并判断。**先交可用的只读事实出口，再删除当前OC逐单检查**，避免出现双方都没校验的空档。不要求OC自行选择报价、调整数量、调用Meridian或计算可用保证金。

优先复用现有合约/行情查询能力；若当前wire没有可调用出口，请只反馈最小查询动作和实际编码JSON，由Relay集中定稿，不再新增模式、gateway或复杂授权平台。必要事实是准确原生合约、交易所、交易日、查询/采集时间、SDK请求关联、tick/手数约束和上下限；缺值如实缺失，不补默认值。同前缀期权等附带行保留审计，完整结束后精确匹配目标，不能取首行或混用期权限价。

测评柜台报价与实盘不同已有事实依据。TEST可显式使用柜台限价来源；不能把它登记为Meridian实盘报价。正常行情由Relay对接Meridian，OC不与Meridian直接协调。

### P1 收敛运行配置与心跳

复用现有主程序和稳定路由，分别表达查询、报单、撤单是否可执行及原因。常驻进程时间与交易授权时间分离，关闭报单后仍能接收迟到回报；不把旧的300秒测评窗口、一报一撤次数、legacy_source或旧回调清零设为普通运行的必备条件。

不要求立即改变wire版本、订单/成交ID或命令回执终态。请交一条新心跳和删改字段表；Relay同步调整严格解析器后再部署。`native_order_snapshot_ready`与`order_projection_ready`继续区分，不为精简而合成“全量订单成功”。当日结算是否已确认按真实状态处理，不重放确认动作。

## 三、Relay执行顺序

1. 已统一本地精确十进制价格检查：准备阶段及原生价格发布前检查复用同一逻辑，越界/非tick/缺约束可定位，不改变OC wire错误码。未知来源、过期证据、映射冲突仍拒绝；这是检查逻辑收敛，不是取消现有门禁。
2. OC给出事实查询出口及新心跳后，接入Relay已有命令登记、收件及来源核验；建立先取事实、后准入、再发送的路径。不要求每笔都查柜台，可按来源/合约/会话及有效期复用，过期才查询，考虑柜台串行流控。
3. 待上述替代路径离线通过后，双方一起移除测评专属重复门禁。当前day模式仍依赖OC逐命令原生检查，**本轮没有单边移除此依赖**。
4. 将已确认的本地订单回报从观察界面继续接入正式业务账本/API/终端；外部待关联项单列，不遮挡本地订单，不伪造费用、成交或终态。扩展买卖/开平前分别验证，不能仅因测试授权放宽就宣称完整功能上线。

资金BizType响应00继续保留原始失败，不用“适配器做减法”将未知范围变成已核验资金。生产普通准入仍需资金/持仓及风险口径，今天一手测评的限定边界不能直接迁移到生产。

## 四、交付与验收

无需大材料包、二进制或再次原则回签。请回实现版本、以上三项完成/未完成情况，以及确实发生变化的心跳/查询/错误JSON；Relay负责协调Meridian。

盘外先验收：

- 价格越界或普通柜台拒绝只影响本单，随后另一笔合法命令仍能处理。
- 合约附带期权行不污染目标；缺末页、超时或转换失败不输出完整成功。
- 行情过期可以通过独立只读查询刷新，不依赖先投递报单；撤单不被报价过期阻断。
- 外部无SysID或关联失败保留原文，本地有效报撤和查询不被拖死。
- 重复命令不重复调用SDK，执行未知不重发；断连/存储失败不伪报成功。
- TEST来源不能用于生产，Relay拒绝错合约/错误映射/过期证据；不自动调整用户价格。

新交易窗口再验收多笔报撤、拒单后继续和真实状态回报。由用户确认窗口后执行；生产保持下单关闭，未获指令不切环境。
