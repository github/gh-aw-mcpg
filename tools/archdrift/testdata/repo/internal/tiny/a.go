package tiny

// Options configures the fixture.
type Options struct {
	Limit int
}

func defaultLimit() int { return newOptions().Limit }
