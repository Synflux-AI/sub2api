package payloadspool

// redactSeg 是「省略视图」中的一段：ph 为 nil 时是原文 b[lo:hi]，否则是替换 b[lo:hi] 的占位符。
type redactSeg struct {
	lo, hi int
	ph     []byte
}

// RedactThenTruncate 先省略 base64 字符串字面量，省略后仍超限时再按头尾比例截断（#405）。
// 与 TruncateHeadTailRedacted 相反的顺序：空间先从图片上腾出，文本尽量完整保留。
//
// 分配量只与输出相关：先扫描出省略区间，在不物化的「省略视图」上计算长度与切点，
// 只把最终保留的部分写出来；EscapedLen(out) <= maxEscaped 恒成立。占位符不会被切开。
// 截断标记中的字节数按原文计（含被截掉区间里已省略的 base64）。
// truncated 表示输出与原文不同（有省略或截断）。
func RedactThenTruncate(b []byte, maxEscaped, headRatioNum, headRatioDen int) (out []byte, truncated bool) {
	if maxEscaped < 0 {
		maxEscaped = 0
	}
	var segs []redactSeg
	last := 0
	scanBase64Strings(b, func(s base64Span) {
		if s.start > last {
			segs = append(segs, redactSeg{lo: last, hi: s.start})
		}
		segs = append(segs, redactSeg{lo: s.start, hi: s.next, ph: appendBase64Placeholder(nil, s.contentLen)})
		last = s.next
	})
	if len(segs) == 0 {
		return TruncateHeadTail(b, maxEscaped, headRatioNum, headRatioDen)
	}
	if last < len(b) {
		segs = append(segs, redactSeg{lo: last, hi: len(b)})
	}

	segEsc := make([]int, len(segs))
	total, rawTotal := 0, 0
	for i, sg := range segs {
		if sg.ph != nil {
			segEsc[i] = EscapedLen(sg.ph)
			rawTotal += len(sg.ph)
		} else {
			segEsc[i] = EscapedLen(b[sg.lo:sg.hi])
			rawTotal += sg.hi - sg.lo
		}
		total += segEsc[i]
	}
	if total <= maxEscaped {
		out = make([]byte, 0, rawTotal)
		for _, sg := range segs {
			out = appendSeg(out, b, sg)
		}
		return out, true
	}

	markerMax := EscapedLen([]byte(truncMarker(len(b))))
	budget := maxEscaped - markerMax
	if budget < 0 {
		return markerOnly(len(b), maxEscaped), true
	}
	headBudget := 0
	if headRatioDen > 0 {
		headBudget = maxEscaped * headRatioNum / headRatioDen
	}
	headBudget = max(0, min(headBudget, budget))

	// 头段：完整段 segs[:headFull]，加上 segs[headFull] 的原文前缀 b[lo:headEnd]。
	headUsed, headFull, headEnd := 0, 0, 0
	for headFull < len(segs) {
		sg := segs[headFull]
		if headUsed+segEsc[headFull] <= headBudget {
			headUsed += segEsc[headFull]
			headEnd = sg.hi
			headFull++
			continue
		}
		if sg.ph == nil {
			k := fitPrefix(b[sg.lo:sg.hi], headBudget-headUsed)
			headUsed += EscapedLen(b[sg.lo : sg.lo+k])
			headEnd = sg.lo + k
		} else {
			headEnd = sg.lo
		}
		break
	}

	// 尾段：segs[tailFull:] 完整，加上 segs[tailFull-1] 的原文后缀 b[tailStart:hi]；不越过 headEnd。
	tailBudget := budget - headUsed
	tailUsed, tailFull, tailStart := 0, len(segs), len(b)
	for tailFull > 0 {
		sg := segs[tailFull-1]
		if sg.lo < headEnd {
			if sg.ph == nil && sg.hi > headEnd {
				k := fitSuffix(b[headEnd:sg.hi], tailBudget-tailUsed)
				tailStart = sg.hi - k
			}
			break
		}
		if tailUsed+segEsc[tailFull-1] <= tailBudget {
			tailUsed += segEsc[tailFull-1]
			tailStart = sg.lo
			tailFull--
			continue
		}
		if sg.ph == nil {
			k := fitSuffix(b[sg.lo:sg.hi], tailBudget-tailUsed)
			tailStart = sg.hi - k
		}
		break
	}

	marker := truncMarker(tailStart - headEnd)
	out = make([]byte, 0, maxEscaped)
	for _, sg := range segs[:headFull] {
		out = appendSeg(out, b, sg)
	}
	if headFull < len(segs) && segs[headFull].ph == nil {
		out = append(out, b[segs[headFull].lo:headEnd]...)
	}
	out = append(out, marker...)
	if tailFull > 0 && segs[tailFull-1].ph == nil && tailStart < segs[tailFull-1].hi {
		out = append(out, b[tailStart:segs[tailFull-1].hi]...)
	}
	for _, sg := range segs[tailFull:] {
		out = appendSeg(out, b, sg)
	}
	return out, true
}

func appendSeg(out, b []byte, sg redactSeg) []byte {
	if sg.ph != nil {
		return append(out, sg.ph...)
	}
	return append(out, b[sg.lo:sg.hi]...)
}
