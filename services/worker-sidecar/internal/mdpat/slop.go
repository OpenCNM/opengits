package mdpat

import "regexp"

// Read-only anti-slop prose telemetry patterns (run ONLY on non-fence, mainline prose
// with inline code spans stripped via armor.MeasureStyleSlop).

// SlopNegParallelismRe matches Chinese/English negative-parallelism ("not X, but Y") phrasing.
var SlopNegParallelismRe = regexp.MustCompile(`(?:不是[^。！？\n]{1,40}而是|并非[^。！？\n]{1,40}而是|不在于[^。！？\n]{1,40}而在于|不仅[^。！？\n]{1,40}(?:更|还|而且)|(?i:\bnot\s+(?:just|merely|simply|only)\b[^.!?\n]{1,60}\bbut\b))`)

// SlopBoldLeadBulletRe matches list items starting with a bolded lead-in label ("- **Term**: ...").
var SlopBoldLeadBulletRe = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+\*\*[^*\n]{1,48}\*\*\s*[:：]`)

// SlopPreachyTailRe matches section-closing elevation or wrap-up clichés (evaluated on section tail sentences).
var SlopPreachyTailRe = regexp.MustCompile(`(?:综上所述|总而言之|总的来说|由此可见|归根结底|正是这种设计|体现了[^。！？\n]{0,24}(?:哲学|精髓|美学|优雅|智慧|基石)|(?i:\b(?:in\s+summary|to\s+summarize|in\s+conclusion|all\s+in\s+all|embodies\s+the\s+(?:philosophy|elegance|essence))\b))`)

// SlopFillerPhraseRe matches teacher/customer-service filler phrases anywhere in mainline prose.
var SlopFillerPhraseRe = regexp.MustCompile(`(?:让我们一起|接下来让我们|你可能会(?:好奇|问|疑惑)|值得一提的是|需要注意的是|值得注意的是|不难发现|显而易见|(?i:\b(?:let'?s\s+(?:dive\s+in|explore|take\s+a\s+closer\s+look)|it\s+is\s+worth\s+noting|you\s+might\s+(?:wonder|ask)|needless\s+to\s+say)\b))`)
