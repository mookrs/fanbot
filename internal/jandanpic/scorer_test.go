package jandanpic_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/mookrs/fanbot/internal/jandan"
	"github.com/mookrs/fanbot/internal/jandanpic"
)

func TestThresholdScorer_Accept(t *testing.T) {
	t.Parallel()

	scorer := jandanpic.NewThresholdScorer(15, 3)

	tests := []struct {
		name  string
		entry jandan.Entry
		want  bool
	}{
		{
			name: "accepts boundary oo=15 xx=5",
			entry: jandan.Entry{
				ID:          1,
				OO:          15,
				XX:          5,
				PictureURLs: []string{"https://img.wangmoyu.com/mw600/a.jpg"},
			},
			want: true,
		},
		{
			name: "rejects oo below threshold",
			entry: jandan.Entry{
				ID:          2,
				OO:          14,
				XX:          0,
				PictureURLs: []string{"https://img.wangmoyu.com/mw600/a.jpg"},
			},
			want: false,
		},
		{
			name: "rejects xx*3 greater than oo",
			entry: jandan.Entry{
				ID:          3,
				OO:          15,
				XX:          6,
				PictureURLs: []string{"https://img.wangmoyu.com/mw600/a.jpg"},
			},
			want: false,
		},
		{
			name: "rejects entry with no pictures",
			entry: jandan.Entry{
				ID:          4,
				OO:          100,
				XX:          0,
				PictureURLs: nil,
			},
			want: false,
		},
		{
			name: "accepts high oo low xx",
			entry: jandan.Entry{
				ID:          5,
				OO:          182,
				XX:          3,
				PictureURLs: []string{"https://img.wangmoyu.com/mw600/b.gif"},
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, scorer.Accept(tt.entry))
		})
	}
}

func TestThresholdScorer_Score(t *testing.T) {
	t.Parallel()

	scorer := jandanpic.NewThresholdScorer(15, 3)
	assert.Equal(t, 0, scorer.Score(jandan.Entry{OO: 15, XX: 5}))
	assert.Equal(t, 173, scorer.Score(jandan.Entry{OO: 182, XX: 3}))
	assert.Equal(t, 50, scorer.Score(jandan.Entry{OO: 50, XX: 0}))
}
