package sync

import (
	"context"
	"testing"

	"github.com/drallgood/audiobookshelf-hardcover-sync/internal/api/hardcover"
	"github.com/drallgood/audiobookshelf-hardcover-sync/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// captureReadUpdates records the object of every UpdateUserBookRead call so a
// test can assert on what Hardcover would have been sent for each read.
func captureReadUpdates(hc *MockHardcoverClient) map[int64]map[string]interface{} {
	updates := make(map[int64]map[string]interface{})
	hc.On("UpdateUserBookRead", mock.Anything, mock.MatchedBy(func(input hardcover.UpdateUserBookReadInput) bool {
		updates[input.ID] = input.Object
		return true
	})).Return(true, nil)
	return updates
}

func TestHandleInProgressBook_OrphanReadIsLinkedToUserBookEdition(t *testing.T) {
	for _, tt := range []struct {
		name            string
		userBookEdition string
		expectEdition   interface{}
	}{
		{name: "user book edition known", userBookEdition: "456", expectEdition: int64(456)},
		{name: "user book edition unknown", userBookEdition: "", expectEdition: nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, hc := createTestService()

			testBook := createTestBook("orphan-read-book", "Test Book", "Test Author", "B08N5KWB9H", "")
			testBook.Progress.CurrentTime = 300
			testBook.Media.Duration = 1000
			book := toAudiobookshelfBook(testBook)

			const userBookID = int64(123)
			hc.On("GetUserBook", mock.Anything, "123").Return(&models.HardcoverBook{
				ID:           "book-123",
				EditionID:    tt.userBookEdition,
				BookStatusID: 2,
			}, nil).Once()

			progressSeconds := 100
			hc.On("GetUserBookReads", mock.Anything, hardcover.GetUserBookReadsInput{UserBookID: userBookID}).
				Return([]hardcover.UserBookRead{
					{ID: 790, ProgressSeconds: &progressSeconds, EditionID: nil},
				}, nil).Once()
			updates := captureReadUpdates(hc)

			require.NoError(t, svc.handleInProgressBook(context.Background(), userBookID, *book, book.ID+":456"))

			require.Contains(t, updates, int64(790))
			assert.Equal(t, int64(300), updates[790]["progress_seconds"])
			if tt.expectEdition == nil {
				assert.NotContains(t, updates[790], "edition_id")
			} else {
				assert.Equal(t, tt.expectEdition, updates[790]["edition_id"])
			}
			hc.AssertNotCalled(t, "InsertUserBookRead", mock.Anything, mock.Anything)
		})
	}
}
