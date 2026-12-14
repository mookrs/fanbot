package jandanpic_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mookrs/fanbot/internal/jandanpic"
)

func TestParseSchedule(t *testing.T) {
	t.Parallel()

	t.Run("sorts and deduplicates slots", func(t *testing.T) {
		t.Parallel()
		sched, err := jandanpic.ParseSchedule("Asia/Shanghai", []string{"21:00", "09:00", "13:30", "09:00"})
		require.NoError(t, err)
		assert.Equal(t, []string{"09:00", "13:30", "21:00"}, sched.Slots())
		assert.Equal(t, "Asia/Shanghai", sched.Location().String())
	})

	t.Run("default schedule has 8 daytime and 2 nighttime slots", func(t *testing.T) {
		t.Parallel()
		sched := jandanpic.DefaultSchedule()
		assert.Equal(t, []string{
			"02:00", "05:00",
			"09:00", "11:00", "13:00", "15:00", "17:00", "19:00", "21:00", "23:00",
		}, sched.Slots())
	})

	t.Run("rejects invalid inputs", func(t *testing.T) {
		t.Parallel()
		_, err := jandanpic.ParseSchedule("Invalid/Zone", []string{"09:00"})
		require.Error(t, err)

		_, err = jandanpic.ParseSchedule("Asia/Shanghai", nil)
		require.Error(t, err)

		for _, bad := range []string{"9:00", "24:00", "12:60", "ab:cd", "12:00:00"} {
			_, err = jandanpic.ParseSchedule("Asia/Shanghai", []string{bad})
			require.Error(t, err, "expected error for %q", bad)
		}
	})
}

func TestSchedule_Next(t *testing.T) {
	t.Parallel()

	sched, err := jandanpic.ParseSchedule("Asia/Shanghai", []string{"02:00", "09:00", "23:00"})
	require.NoError(t, err)
	loc := sched.Location()

	tests := []struct {
		name  string
		after time.Time
		want  time.Time
	}{
		{
			name:  "before first slot of day",
			after: time.Date(2026, 12, 14, 0, 30, 0, 0, loc),
			want:  time.Date(2026, 12, 14, 2, 0, 0, 0, loc),
		},
		{
			name:  "exact match advances to next slot",
			after: time.Date(2026, 12, 14, 9, 0, 0, 0, loc),
			want:  time.Date(2026, 12, 14, 23, 0, 0, 0, loc),
		},
		{
			name:  "between slots picks upcoming slot",
			after: time.Date(2026, 12, 14, 15, 45, 12, 0, loc),
			want:  time.Date(2026, 12, 14, 23, 0, 0, 0, loc),
		},
		{
			name:  "after last slot wraps to next day first slot",
			after: time.Date(2026, 12, 14, 23, 0, 1, 0, loc),
			want:  time.Date(2026, 12, 15, 2, 0, 0, 0, loc),
		},
		{
			name:  "converts UTC input to configured timezone",
			after: time.Date(2026, 12, 14, 0, 59, 0, 0, time.UTC), // 08:59 Asia/Shanghai
			want:  time.Date(2026, 12, 14, 9, 0, 0, 0, loc),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := sched.Next(tt.after)
			assert.True(t, got.Equal(tt.want), "got %v, want %v", got, tt.want)
		})
	}
}
