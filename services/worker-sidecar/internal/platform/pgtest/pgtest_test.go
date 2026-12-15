package pgtest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListPrismaMigrationFiles(t *testing.T) {
	dir, dirs, err := listPrismaMigrationFiles()
	require.NoError(t, err)
	assert.NotEmpty(t, dir)
	require.NotEmpty(t, dirs)
	assert.Equal(t, "20260827000000_init", dirs[0])
	assert.IsIncreasing(t, dirs)
}
