package armor

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMeasureStyleSlop_ChomskyIsolationAndSignals(t *testing.T) {
	t.Run("excludes code fences, mermaid, JSON widgets, inline code, and deep-dive blocks", func(t *testing.T) {
		body := strings.Join([]string{
			"## 核心调度",
			"",
			"调度器按自由槽位实时认领任务，避免慢章节拖死并发池，标记符 `不是A而是B——综上所述` 不计入正文。",
			"",
			"```go // internal/runner.go#pump",
			"// 不是线程安全，而是单协程认领——综上所述这体现了哲学",
			"// - **加粗列表**：围栏内不应计入",
			"```",
			"",
			"```tradeoff-matrix",
			"{\"title\":\"综上所述，并非如此而是权衡——架构哲学\"}",
			"```",
			"",
			"<details data-layer=\"deep\">",
			"<summary>深潜细节：不是这样而是那样</summary>",
			"",
			"综上所述，深潜块内的尾句与值得一提的是均不污染主线口径。",
			"",
			"</details>",
		}, "\n")

		s := MeasureStyleSlop(body)
		assert.Greater(t, s.ProseUnits, 15)
		assert.Equal(t, 0, s.NegParallelismCount)
		assert.Equal(t, 0, s.MaxBoldLeadBulletRun)
		assert.Equal(t, 0, s.PreachyTailCount)
		assert.Equal(t, 0, s.FillerPhraseCount)
		assert.Equal(t, 0.0, s.EmDashPerK)
		assert.Equal(t, 0.0, s.ListLineRatio)
	})

	t.Run("separates section-tail elevation from mid-section teacher filler phrases", func(t *testing.T) {
		body := strings.Join([]string{
			"## 动态字符串设计",
			"",
			"让我们一起看看 SDS 的内存布局。值得一提的是，SDS 的设计并非简单的字符串封装，而是对内存布局的权衡——它不仅减少了分配次数，更兼顾了兼容性。",
			"",
			"- **二进制安全**：通过显式长度字段支持任意字节。",
			"- **预分配策略**：扩容时按需预留冗余空间。",
			"- **惰性释放**：缩容时不立即归还内存。",
			"- **多级头部**：按长度选择紧凑结构体。",
			"",
			"综上所述，这一设计体现了克制的架构哲学。",
			"",
			"## 另一节",
			"",
			"需要注意的是，具体实现见 `src/sds.c` 的分配逻辑。",
			"",
			"当请求长度超过一兆字节时，步长从翻倍退化为固定一兆增量，防止大块内存碎片抖动。",
		}, "\n")

		s := MeasureStyleSlop(body)
		assert.Greater(t, s.ProseUnits, 80)
		assert.Equal(t, 2, s.NegParallelismCount)
		assert.Greater(t, s.NegParallelismPerK, 10.0)
		assert.Equal(t, 4, s.MaxBoldLeadBulletRun)
		assert.Equal(t, 1, s.PreachyTailCount, "only section 1 ends with a preachy wrap-up tail")
		assert.Equal(t, 3, s.FillerPhraseCount, "must catch mid-section 让我们一起 / 值得一提的是 / 需要注意的是")
		assert.Greater(t, s.FillerPhrasePerK, 15.0)
		assert.Greater(t, s.EmDashPerK, 5.0)
		assert.Greater(t, s.ListLineRatio, 0.3)
		assert.Greater(t, s.ParaLenStdDevNorm, 5.0)
	})

	t.Run("does not split English lastProseSentence on dotted tokens or versions", func(t *testing.T) {
		body := strings.Join([]string{
			"## Allocator",
			"",
			"Let's dive in. In v1.2 the allocator lives in src/zmalloc.c and avoids extra locks. In conclusion, this embodies the philosophy of minimalism.",
		}, "\n")

		s := MeasureStyleSlop(body)
		assert.Equal(t, 1, s.PreachyTailCount)
		assert.Equal(t, 1, s.FillerPhraseCount)

		clean := strings.Join([]string{
			"## Allocator",
			"",
			"See v1.2 in src/zmalloc.c for alignment details.",
		}, "\n")
		assert.Equal(t, "See v1.2 in src/zmalloc.c for alignment details.", lastProseSentence(clean))
	})

	t.Run("plain <details> summary line is excluded from prose paragraph stats", func(t *testing.T) {
		body := strings.Join([]string{
			"<details>",
			"<summary>展开查看</summary>",
			"",
			"这是一段正常的主线说明。",
			"",
			"</details>",
		}, "\n")
		s := MeasureStyleSlop(body)
		assert.Equal(t, 11, s.ProseUnits)
	})
}
