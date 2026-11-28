package sandbox

// OutputBuffer truncates at limit like Keel TS.
type OutputBuffer struct {
	text      string
	truncated bool
	limit     int
}

func NewOutputBuffer(limit int) *OutputBuffer {
	if limit < 1 {
		limit = CommandOutputLimit
	}
	return &OutputBuffer{limit: limit}
}

func (o *OutputBuffer) Text() string    { return o.text }
func (o *OutputBuffer) Truncated() bool { return o.truncated }

func (o *OutputBuffer) Push(chunk string) {
	if o.truncated || chunk == "" {
		return
	}
	room := o.limit - len(o.text)
	if len(chunk) <= room {
		o.text += chunk
		return
	}
	if room > 0 {
		o.text += chunk[:room]
	}
	o.truncated = true
	markAt := o.limit - len(OutputMark)
	if markAt < 0 {
		markAt = 0
	}
	mark := OutputMark
	if len(mark) > o.limit-markAt {
		mark = mark[:o.limit-markAt]
	}
	o.text = o.text[:markAt] + mark
}

func (o *OutputBuffer) Take() string {
	out := o.text
	o.text = ""
	return out
}

func Clip(text string, limit int) (string, bool) {
	if limit < 1 {
		limit = CommandOutputLimit
	}
	if len(text) <= limit {
		return text, false
	}
	markAt := limit - len(OutputMark)
	if markAt < 0 {
		markAt = 0
	}
	mark := OutputMark
	if len(mark) > limit-markAt {
		mark = mark[:limit-markAt]
	}
	return text[:markAt] + mark, true
}

func OutputLimit(value *int) int {
	if value == nil || *value < 1 {
		return CommandOutputLimit
	}
	return *value
}
