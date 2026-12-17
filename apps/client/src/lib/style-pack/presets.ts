import { parseStylePackSnapshot, type StylePackIR } from './schema';

export const DEFAULT_OFFICIAL_STYLE_PACK_ID = 'official:engineer-notes@v1';

// Official atomic StylePacks compiled with authentic engineering negative/positive pairs.
// Each pack governs craft (opening moves, code cadence, contrastive prose anchors, visual restraint)
// while leaving scope, chapter topology, and code-slot truth to bookBrief + Go sidecar.
export const OFFICIAL_STYLE_PACKS: readonly StylePackIR[] = [
  {
    version: 1,
    id: 'official:engineer-notes@v1',
    name: '工程师手记',
    description: '像源码作者的内部设计文档：结论先行、短句干脆、重边界代价、克制视觉装饰。',
    compatiblePresets: ['standard', 'deep'],
    moveGrammar: {
      openingMoves: ['invariant_first', 'data_layout_first', 'trace_first', 'counterexample_first'],
      sectionTransitions: [
        'invariant_or_constraint -> core_struct -> execution_path -> cost_boundary',
        'concrete_input -> state_mutation -> failure_mode',
      ],
      closingRule: '每节讲完最后一个源码机制或边界条件即停笔，严禁追加总结升华尾句。',
    },
    codeCadence: {
      introBeforeCode: 'one_sentence_conclusion',
      maxConsecutiveCodeBlocks: 1,
      preferInlineOriginCitation: true,
    },
    contrastiveAtoms: [
      {
        move: 'opening_hook',
        aiSlop: '动态字符串的设计并非简单的结构体封装，而是对内存与缓存局部性的极致权衡——它不仅降低了分配开销，更体现了克制的工程哲学。',
        humanTarget: '这套字符串把长度和容量字段紧贴在返回指针左侧，一次 malloc 解决头和数据，同时兼容标准 C 字符串函数；代价是扩容后指针地址会变，调用方必须接住返回值。',
      },
      {
        move: 'data_layout',
        aiSlop: '让我们一起深入探索核心状态结构体的字段设计：- **队列容量**：控制最大缓冲；- **原子游标**：保证无锁读取；- **状态位标**：维护生命周期。',
        humanTarget: '环形缓冲结构体只保留读写两个原子游标和一块固定切片。容量强制取 2 的幂，这样取模退化为位与运算，热路径上省掉整数除法。',
      },
      {
        move: 'trace_walkthrough',
        aiSlop: '接下来，我们沿着主循环逐步剖析请求是如何被优雅地分发、调度并最终落盘的。',
        humanTarget: '请求进入分发器后先查本地路由表，未命中才回退到全局锁；整个热路径只在跨分片迁移时碰一次互斥锁。',
      },
      {
        move: 'mechanism_proof',
        aiSlop: '值得注意的是，这段核心逻辑非常巧妙地利用了双表结构来平滑分摊扩容带来的性能抖动。',
        humanTarget: '扩容时新旧两张哈希表同时存活，每次读写顺手搬迁 1 个桶，把 O(N) 停顿拆成均摊 O(1)；代价是迁移期间查找最多查两张表。',
      },
      {
        move: 'tradeoff_boundary',
        aiSlop: '综上所述，这种零拷贝机制在提升吞吐的同时，也需要开发者在实际业务中谨慎权衡其局限性。',
        humanTarget: '零拷贝省掉了一次堆复制，但缓冲所有权留在调用方手里：只要跨协程异步消费，就必须显式 Clone，否则会读到被复用的脏内存。',
      },
      {
        move: 'pitfall_case',
        aiSlop: '你可能会好奇为什么这里不直接覆盖写回，其实这背后隐藏着一个容易忽视的并发陷阱。',
        humanTarget: '这里用 CAS 校验旧版本号而不是直接 UPDATE：并发触发全书审计替换时，后落盘的旧任务会因为版本号不匹配直接退出，不会覆盖新内容。',
      },
      {
        move: 'closing_receipt',
        aiSlop: '总而言之，通过上述几章的深入剖析，我们不仅掌握了底层源码，更领略了系统设计的精髓与美学。',
        humanTarget: '把全书几处核心边界收拢到一张对照表：哪些收益来自数据布局紧凑，哪些靠牺牲调用方 ergonomics 换来，以及什么场景下不该照搬。',
      },
    ],
    visualQuota: {
      maxMermaid: 1,
      maxWidgets: 1,
      maxCallouts: 1,
      allowEmptyVisualOnUtilityChapter: true,
    },
    proseRules: [
      'Write like an internal engineering design doc: lead with the concrete invariant or decision, keep prose plain and direct.',
      'Preserve clear ### subheadings and scannable lists, but compress wordy framing and rhetorical padding inside every item and callout.',
      'State concrete failure modes and engineering costs directly in active voice rather than framing them through evaluative praise or mock contrasts.',
    ],
  },
  {
    version: 1,
    id: 'official:source-detective@v1',
    name: '源码推演',
    description: '像带着读代码复盘破案：从反直觉边界或单测契约切入，沿执行主干逐层剥开。',
    compatiblePresets: ['standard', 'deep'],
    moveGrammar: {
      openingMoves: ['counterexample_first', 'invariant_first', 'trace_first', 'data_layout_first'],
      sectionTransitions: [
        'failing_edge_case -> naive_attempt -> source_mechanism -> invariant_proof',
        'test_assertion -> call_chain -> state_transition -> caveat',
      ],
      closingRule: '以“如果删掉这行守卫会发生什么”或具体边界条件收尾，不写泛泛总结。',
    },
    codeCadence: {
      introBeforeCode: 'scenario_then_code',
      maxConsecutiveCodeBlocks: 1,
      preferInlineOriginCitation: true,
    },
    contrastiveAtoms: [
      {
        move: 'opening_hook',
        aiSlop: '在本章中，我们将全面剖析锁分离与取消传播机制，理解其高并发架构的精妙之处。',
        humanTarget: '如果把长耗时 LLM 调用包在数据库事务锁里，并发一上来连接池会在 10 秒内打满。这段代码把锁作用域压到了 5 毫秒的抢占事务里。',
      },
      {
        move: 'mechanism_proof',
        aiSlop: '通过引入状态机与心跳续约，系统实现了高可靠的任务调度与容错恢复。',
        humanTarget: '调度器抢占任务时只写一个租约截止时间，不维持长连接；worker 崩溃后，下一轮扫描看到超时租约直接把状态翻回 QUEUED。',
      },
      {
        move: 'pitfall_case',
        aiSlop: '需要注意的是，边界条件处理不当可能会导致意想不到的错误。',
        humanTarget: '去掉这行重入判断后，同一文档在重试窗口内会被两个协程同时提交分片，最终触发外键冲突。',
      },
      {
        move: 'tradeoff_boundary',
        aiSlop: '这种设计不仅提升了吞吐量，更在复杂度与可维护性之间取得了完美平衡。',
        humanTarget: '把校验前置到写入期换来了读路径零计算，但任何上游字段新增都必须同步更新跨语言黄金用例，否则双端哈希会静默分叉。',
      },
    ],
    visualQuota: {
      maxMermaid: 2,
      maxWidgets: 2,
      maxCallouts: 1,
      allowEmptyVisualOnUtilityChapter: true,
    },
    proseRules: [
      'Frame explanations as a root-cause investigation: concrete edge case or assertion -> mechanism -> exact consequence if the guard is removed.',
      'Preserve structure and transitions while replacing evaluative commentary with counterfactual cause-and-effect reasoning.',
    ],
  },
  {
    version: 1,
    id: 'official:veteran-brief@v1',
    name: '老手速览',
    description: '高信息密度极简版：零寒暄、零比喻，直给核心布局、不变量、源码锚点与代价清单。',
    compatiblePresets: ['standard', 'deep'],
    moveGrammar: {
      openingMoves: ['data_layout_first', 'invariant_first', 'trace_first'],
      sectionTransitions: [
        'contract -> hot_path -> edge_cases',
        'state_fields -> transitions -> cost_bounds',
      ],
      closingRule: '最后一个边界条件写完即结束，严禁复述前文。',
    },
    codeCadence: {
      introBeforeCode: 'contract_first',
      maxConsecutiveCodeBlocks: 1,
      preferInlineOriginCitation: true,
    },
    contrastiveAtoms: [
      {
        move: 'opening_hook',
        aiSlop: '我们可以把事件调度器想象成一位经验丰富的交通指挥官，它有条不紊地协调着每一个请求。',
        humanTarget: '调度器维护一个无屏障并发槽位计数器，单任务完成即通过缓冲 channel 触发下一次认领。',
      },
      {
        move: 'mechanism_proof',
        aiSlop: '为了更好地理解这部分逻辑，让我们先从宏观层面梳理一下整体流程，再深入代码细节。',
        humanTarget: '热路径三步：索引查询已有节点（<2ms）→ 按 dirStructHash 判鲜 → 失配时按 owner/repo@sha 走 singleflight 后台播种。',
      },
      {
        move: 'tradeoff_boundary',
        aiSlop: '虽然这种做法非常优雅，但在极端情况下仍然存在一定局限性。',
        humanTarget: '单进程内存 singleflight 无法跨多副本去重；多实例部署下同 commit 首次请求最多产生 N 次幂等 upsert。',
      },
    ],
    visualQuota: {
      maxMermaid: 1,
      maxWidgets: 1,
      maxCallouts: 0,
      allowEmptyVisualOnUtilityChapter: true,
    },
    proseRules: [
      'Maximize information density: strip decorative metaphors, throat-clearing, and redundant qualifiers while keeping all headings, lists, and anchors.',
      'State complexity bounds, memory costs, lock granularity, and failure boundaries in tight, direct clauses.',
    ],
  },
  {
    version: 1,
    id: 'official:intuitive-dialogue@v1',
    name: '直觉对话',
    description: '适合跨领域读者：保留接地气的工程直觉桥接，同时严格禁掉 AI 客服腔与升华套话。',
    compatiblePresets: ['standard', 'deep', 'analogy'],
    moveGrammar: {
      openingMoves: ['problem_first', 'counterexample_first', 'trace_first'],
      sectionTransitions: [
        'real_problem -> concrete_mental_model -> source_proof -> boundary',
        'familiar_pattern -> codebase_difference -> gotcha',
      ],
      closingRule: '用一句直白提醒收住本章最容易踩的坑，不写鸡汤式升华。',
    },
    codeCadence: {
      introBeforeCode: 'scenario_then_code',
      maxConsecutiveCodeBlocks: 1,
      preferInlineOriginCitation: true,
    },
    contrastiveAtoms: [
      {
        move: 'opening_hook',
        aiSlop: '欢迎来到本章！让我们一起揭开渐进式哈希表扩容的神秘面纱，感受底层设计的优雅之美。',
        humanTarget: '如果一张存了 100 万个键的哈希表一次性扩容，单线程服务会直接卡死几百毫秒。这里解决卡顿的办法很朴素：把搬家拆到每次读写里顺手做一点。',
      },
      {
        move: 'mechanism_proof',
        aiSlop: '不难发现，该机制并非传统意义上的阻塞队列，而是一种兼顾公平与效率的创新范式。',
        humanTarget: '和按批次等整批跑完再发下一批不同，这里只要腾出一个空槽就立刻补进新任务，所以一个慢章节不会拖住旁边已经空出来的并发位。',
      },
      {
        move: 'tradeoff_boundary',
        aiSlop: '综上所述，开发者在享受高性能的同时，也需要牢记其背后的工程权衡。',
        humanTarget: '这种写法对读多写少很省内存，但如果你需要频繁在头部插入元素，每次移动整段内存反而比链表更慢。',
      },
    ],
    visualQuota: {
      maxMermaid: 1,
      maxWidgets: 1,
      maxCallouts: 2,
      allowEmptyVisualOnUtilityChapter: true,
    },
    proseRules: [
      'Write like a senior teammate explaining a system over a whiteboard: keep grounded engineering intuition and smooth transitions without patronizing filler.',
      'Break dense nested clauses into natural, conversational sentences that explain intent plainly before citing code details.',
    ],
  },
] as const;

export interface StylePackPreviewSample {
  packId: string;
  sampleTopic: string;
  excerpt: string;
}

// Static side-by-side 150-char previews on one shared snippet (LRU cache eviction) for UI selection at 0 LLM cost.
export const OFFICIAL_STYLE_PACK_PREVIEWS: readonly StylePackPreviewSample[] = [
  {
    packId: 'official:engineer-notes@v1',
    sampleTopic: 'LRU 淘汰路径',
    excerpt:
      '命中缓存时通过哈希表 O(1) 定位节点并挪到链表头，满容后直接摘除尾节点并删表项。用侵入式双向链表省掉了每次查表后的额外节点分配；代价是读写都需要改链表指针，读多写少场景下纯互斥锁会成为瓶颈。',
  },
  {
    packId: 'official:source-detective@v1',
    sampleTopic: 'LRU 淘汰路径',
    excerpt:
      '如果只用哈希表加时间戳，淘汰最久未用键必须 O(N) 扫全表。源码把节点同时挂进 map 和双向链表：Get 命中后触发 moveToFront，Put 超容时先摘 tail.prev 再删 map 键——删错顺序会留下悬空键导致内存泄漏。',
  },
  {
    packId: 'official:veteran-brief@v1',
    sampleTopic: 'LRU 淘汰路径',
    excerpt:
      '结构：map[K]*entry + 哨兵双向链表，Get/Put 均 O(1)。不变量：len(map) == list.Len() <= cap；淘汰顺序为先摘尾节点再删 map。瓶颈：Get 写链表指针导致无法退化为 RLock，高并发需外层分片。',
  },
  {
    packId: 'official:intuitive-dialogue@v1',
    sampleTopic: 'LRU 淘汰路径',
    excerpt:
      '查得快靠哈希表，排先后靠双向链表——把两者合在一张节点结构里，每次读到旧数据就把它提到队首，容量满了直接丢掉队尾那条。唯一要注意的是：哪怕只是读取，它也在改链表顺序，所以并发读写必须加写锁。',
  },
] as const;

const PACK_BY_ID = new Map<string, StylePackIR>();
for (const pack of OFFICIAL_STYLE_PACKS) {
  PACK_BY_ID.set(pack.id.toLowerCase(), pack);
  const shortSlug = pack.id
    .replace(/^official:/i, '')
    .replace(/@v\d+$/i, '')
    .toLowerCase();
  if (shortSlug) {
    PACK_BY_ID.set(shortSlug, pack);
  }
}

export function lookupOfficialStylePack(idOrSlug: string): StylePackIR | null {
  const key = idOrSlug.trim().toLowerCase();
  if (!key) return null;
  return PACK_BY_ID.get(key) ?? null;
}

export function isStylePackDisabledForPreset(stylePreset?: unknown): boolean {
  if (typeof stylePreset !== 'string') return false;
  const norm = stylePreset.trim().toLowerCase();
  return norm === 'cheatsheet' || norm === 'faithful';
}

export function isStylePackCompatibleWithPreset(
  pack: StylePackIR,
  stylePreset?: unknown,
): boolean {
  if (isStylePackDisabledForPreset(stylePreset)) return false;
  const norm =
    typeof stylePreset === 'string' && stylePreset.trim()
      ? stylePreset.trim().toLowerCase()
      : 'standard';
  return pack.compatiblePresets.some((p) => p.toLowerCase() === norm);
}

export function resolveCanonicalStylePackId(
  rawId?: unknown,
  stylePreset?: unknown,
): string | null {
  if (isStylePackDisabledForPreset(stylePreset)) return null;
  if (typeof rawId !== 'string' || !rawId.trim()) return null;
  const pack = lookupOfficialStylePack(rawId);
  return pack ? pack.id : null;
}

export function getOfficialStylePackPreview(packId: string): StylePackPreviewSample | null {
  const pack = lookupOfficialStylePack(packId);
  if (!pack) return null;
  return OFFICIAL_STYLE_PACK_PREVIEWS.find((p) => p.packId === pack.id) ?? null;
}

// Resolves a StylePack from either a frozen snapshot object or an official pack ID/slug.
// Strictly disables narrative StylePacks on cheatsheet/faithful presets to preserve single-authority boundaries.
export function resolveStylePackForLesson(
  rawPackOrId: unknown,
  stylePreset?: unknown,
): StylePackIR | null {
  if (isStylePackDisabledForPreset(stylePreset)) {
    return null;
  }
  if (!rawPackOrId) return null;
  if (typeof rawPackOrId === 'string') {
    return lookupOfficialStylePack(rawPackOrId);
  }
  if (typeof rawPackOrId === 'object') {
    return parseStylePackSnapshot(rawPackOrId);
  }
  return null;
}
