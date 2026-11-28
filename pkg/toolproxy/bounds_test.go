package toolproxy

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestHeld_DropsExpiredTokensOnceItHoldsItsBound(t *testing.T) {
	var h held
	now := time.Now()
	for i := range maxHeld {
		h.hold("uid-"+strconv.Itoa(i), "tool", "token", now.Add(time.Minute), now)
	}
	h.hold("live", "tool", "token", now.Add(2*time.Hour), now)
	assert.Equal(t, maxHeld+1, h.size(), "control: nothing has expired")
	later := now.Add(time.Hour)
	h.hold("next", "tool", "token", later.Add(time.Hour), later)
	assert.Equal(t, 2, h.size(), "the expired tokens are kept")
	_, ok := h.token("live", "tool", later)
	assert.True(t, ok, "a token still alive is dropped")
}

func TestLimits_DropsIdleLimitersOnceItHoldsItsBound(t *testing.T) {
	l := &limits{burst: 2, every: time.Second}
	now := time.Now()
	l.allow("busy", now)
	l.allow("busy", now)
	assert.False(t, l.allow("busy", now), "control: the busy bot is past its limit")
	for i := range maxLimiters - 1 {
		l.allow("bot-"+strconv.Itoa(i), now)
	}
	assert.Equal(t, maxLimiters, l.size(), "control: every limiter held before the bound")
	later := now.Add(time.Second)
	l.allow("new", later)
	assert.Less(t, l.size(), maxLimiters, "the idle limiters are kept")
	assert.True(t, l.allow("busy", later), "the busy bot's one call given back")
	assert.False(t, l.allow("busy", later), "a limiter not yet full again is dropped, giving its bot a new burst")
}
