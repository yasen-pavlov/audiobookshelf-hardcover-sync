package sync

import (
	"context"
	"path/filepath"
	"testing"
	"time"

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

func readUpdate(id int64, object map[string]interface{}) interface{} {
	return mock.MatchedBy(func(input hardcover.UpdateUserBookReadInput) bool {
		return input.ID == id && assert.ObjectsAreEqual(object, input.Object)
	})
}

// replaceReadsOnUpdate serves reads the way Hardcover does: an update replaces
// the whole read, so a column left out of the object is cleared. Later lookups
// return the updated reads.
func replaceReadsOnUpdate(hc *MockHardcoverClient, userBookID int64, reads []hardcover.UserBookRead) {
	hc.On("GetUserBookReads", mock.Anything, hardcover.GetUserBookReadsInput{UserBookID: userBookID}).Return(reads, nil)
	hc.On("UpdateUserBookRead", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		input := args.Get(1).(hardcover.UpdateUserBookReadInput)
		for i := range reads {
			if reads[i].ID != input.ID {
				continue
			}
			replaced := hardcover.UserBookRead{ID: input.ID, UserBookID: userBookID}
			if editionID, ok := input.Object["edition_id"].(int64); ok {
				replaced.EditionID = &editionID
			}
			if startedAt, ok := input.Object["started_at"].(string); ok {
				replaced.StartedAt = &startedAt
			}
			if finishedAt, ok := input.Object["finished_at"].(string); ok {
				replaced.FinishedAt = &finishedAt
			}
			switch seconds := input.Object["progress_seconds"].(type) {
			case int:
				replaced.ProgressSeconds = &seconds
			case int64:
				replaced.ProgressSeconds = intPointer(int(seconds))
			}
			if pages, ok := input.Object["progress_pages"].(int); ok {
				replaced.ProgressPages = &pages
			}
			reads[i] = replaced
		}
	}).Return(true, nil)
}

func TestHandleInProgressBook_OrphanReadIsLinkedToUserBookEdition(t *testing.T) {
	for _, tt := range []struct {
		name            string
		userBookEdition string
		expectEdition   interface{}
	}{
		{name: "user book edition known", userBookEdition: "456", expectEdition: int64(456)},
		{name: "user book edition unknown", userBookEdition: "", expectEdition: nil},
		{name: "user book without an edition", userBookEdition: "0", expectEdition: nil},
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

func TestHandleInProgressBook_ProgressUpdateKeepsTheReadsOwnEdition(t *testing.T) {
	svc, hc := createTestService()

	testBook := createTestBook("own-edition-book", "Test Book", "Test Author", "B08N5KWB9H", "")
	testBook.Progress.CurrentTime = 300
	testBook.Media.Duration = 1000
	book := toAudiobookshelfBook(testBook)

	// The read sits on the edition matched for this item, which is not the
	// edition the user book points at.
	const userBookID = int64(123)
	readEdition := int64(999)
	hc.On("GetUserBook", mock.Anything, "123").Return(&models.HardcoverBook{
		ID:           "book-123",
		EditionID:    "456",
		BookStatusID: 2,
	}, nil).Once()

	progressSeconds := 100
	hc.On("GetUserBookReads", mock.Anything, hardcover.GetUserBookReadsInput{UserBookID: userBookID}).
		Return([]hardcover.UserBookRead{
			{ID: 790, ProgressSeconds: &progressSeconds, EditionID: &readEdition},
		}, nil).Once()
	updates := captureReadUpdates(hc)

	require.NoError(t, svc.handleInProgressBook(context.Background(), userBookID, *book, book.ID+":999"))

	require.Contains(t, updates, int64(790))
	assert.Equal(t, int64(300), updates[790]["progress_seconds"])
	assert.Equal(t, readEdition, updates[790]["edition_id"])
}

func TestHandleInProgressBook_ClosingStaleOrphanRereadLinksUserBookEdition(t *testing.T) {
	svc, hc := createTestService()

	testBook := createTestBook("stale-orphan-reread", "Shift", "Hugh Howey", "B0BKR7LNQ9", "")
	testBook.Progress.CurrentTime = 20000
	testBook.Media.Duration = 50000
	testBook.Progress.StartedAt = time.Date(2026, time.April, 2, 12, 0, 0, 0, time.UTC).UnixMilli()
	book := toAudiobookshelfBook(testBook)

	const (
		userBookID  = int64(7782662)
		staleReadID = int64(5038810)
	)
	audioEdition := int64(32058624)
	hc.On("GetUserBook", mock.Anything, "7782662").Return(&models.HardcoverBook{
		ID:           "427963",
		EditionID:    "32058624",
		BookStatusID: 2,
	}, nil).Once()

	// An unfinished read without an edition that started before the latest
	// finished audio read: it is closed and a new active read is created.
	staleProgress, staleStarted := 1000, "2025-06-02"
	priorStarted, priorFinished, priorProgress := "2025-06-01", "2025-06-10", 50000
	hc.On("GetUserBookReads", mock.Anything, hardcover.GetUserBookReadsInput{UserBookID: userBookID}).
		Return([]hardcover.UserBookRead{
			{ID: staleReadID, ProgressSeconds: &staleProgress, ProgressPages: intPointer(40), StartedAt: &staleStarted, EditionID: nil},
			{ID: 2901494, StartedAt: &priorStarted, FinishedAt: &priorFinished, EditionID: &audioEdition, ProgressSeconds: &priorProgress, Progress: 100},
		}, nil).Once()
	hc.On("GetUserBookReads", mock.Anything, mock.Anything).Return([]hardcover.UserBookRead{}, nil)
	hc.On("InsertUserBookRead", mock.Anything, mock.Anything).Return(999999, nil).Once()
	updates := captureReadUpdates(hc)

	require.NoError(t, svc.handleInProgressBook(context.Background(), userBookID, *book, book.ID+":32058624"))

	require.Contains(t, updates, staleReadID)
	assert.Equal(t, priorFinished, updates[staleReadID]["finished_at"])
	assert.Equal(t, staleStarted, updates[staleReadID]["started_at"])
	assert.Equal(t, audioEdition, updates[staleReadID]["edition_id"])
	assert.Equal(t, 40, updates[staleReadID]["progress_pages"])
	hc.AssertExpectations(t)
}

func TestHandleInProgressBook_ProgressUpdateKeepsTheReadsOtherColumns(t *testing.T) {
	svc, hc := createTestService()
	book := toAudiobookshelfBook(createTestBook("own-start-book", "Test Book", "Test Author", "B08N5KWB9H", ""))
	book.Progress.CurrentTime = 300
	book.Progress.StartedAt = time.Date(2026, time.April, 2, 12, 0, 0, 0, time.UTC).UnixMilli()
	book.Media.Duration = 1000
	hc.On("GetUserBook", mock.Anything, "123").Return(&models.HardcoverBook{
		ID: "book-123", EditionID: "456", BookStatusID: 2,
	}, nil).Once()
	hc.On("GetUserBookReads", mock.Anything, hardcover.GetUserBookReadsInput{UserBookID: 123}).
		Return([]hardcover.UserBookRead{{
			ID: 790, EditionID: int64Pointer(456), StartedAt: stringPointer("2026-03-01"), ProgressSeconds: intPointer(100), ProgressPages: intPointer(40),
		}}, nil).Once()
	updates := captureReadUpdates(hc)

	require.NoError(t, svc.handleInProgressBook(context.Background(), 123, *book, book.ID+":456"))

	assert.Equal(t, map[string]interface{}{
		"edition_id":       int64(456),
		"started_at":       "2026-03-01",
		"progress_seconds": int64(300),
		"progress_pages":   40,
	}, updates[790])
}

func TestRestoreFinishedReadDates_KeepsTheReadsOtherColumns(t *testing.T) {
	svc, hc := createTestService()
	reads := []hardcover.UserBookRead{
		{ID: 100, UserBookID: 789, EditionID: int64Pointer(456), StartedAt: stringPointer("2025-05-01"), FinishedAt: stringPointer("2026-10-02"), ProgressSeconds: intPointer(3600)},
		{ID: 101, UserBookID: 789, EditionID: int64Pointer(111), StartedAt: stringPointer("2023-01-01"), FinishedAt: stringPointer("2026-10-02"), ProgressPages: intPointer(60)},
	}
	replaceReadsOnUpdate(hc, 789, reads)

	require.NoError(t, svc.restoreFinishedReadDates(context.Background(), 789, map[int64]string{100: "2025-06-01", 101: ""}))

	assert.Equal(t, []hardcover.UserBookRead{
		{ID: 100, UserBookID: 789, EditionID: int64Pointer(456), StartedAt: stringPointer("2025-05-01"), FinishedAt: stringPointer("2025-06-01"), ProgressSeconds: intPointer(3600)},
		{ID: 101, UserBookID: 789, EditionID: int64Pointer(111), StartedAt: stringPointer("2023-01-01"), ProgressPages: intPointer(60)},
	}, reads)
}

func TestHandleFinishedBook_ClosingAReadAlwaysSendsAnEdition(t *testing.T) {
	ownEdition := int64(111)
	for _, tt := range []struct {
		name          string
		readEdition   *int64
		expectEdition int64
	}{
		{name: "read without edition gets the matched edition", readEdition: nil, expectEdition: 456},
		{name: "read keeps its own edition", readEdition: &ownEdition, expectEdition: 111},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, hc := createTestService()
			svc.config = createTestConfigForTests(true)
			svc.statePath = filepath.Join(t.TempDir(), "state.json")

			const userBookID = int64(123)
			hc.On("GetUserBook", mock.Anything, "123").Return(&models.HardcoverBook{
				ID:           "book-123",
				UserBookID:   "123",
				BookStatusID: 2,
			}, nil)
			reads := []hardcover.UserBookRead{{
				ID:              1,
				UserBookID:      userBookID,
				StartedAt:       stringPointer("2023-01-01"),
				ProgressSeconds: intPointer(1800),
				ProgressPages:   intPointer(120),
				EditionID:       tt.readEdition,
			}}
			replaceReadsOnUpdate(hc, userBookID, reads)
			hc.On("UpdateUserBookStatus", mock.Anything, mock.Anything).Return(nil)

			book := convertTestBookToModel(createTestFinishedBook("finished-orphan", "Test Book", "Test Author", "B123456789", ""))
			require.NoError(t, svc.HandleFinishedBook(context.Background(), book, "456", userBookID))

			require.NotNil(t, reads[0].FinishedAt)
			assert.Equal(t, int64Pointer(tt.expectEdition), reads[0].EditionID)
			assert.Equal(t, stringPointer("2023-01-01"), reads[0].StartedAt)
			assert.Equal(t, intPointer(1800), reads[0].ProgressSeconds)
			assert.Equal(t, intPointer(120), reads[0].ProgressPages)
		})
	}
}
