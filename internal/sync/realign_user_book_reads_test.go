package sync

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/drallgood/audiobookshelf-hardcover-sync/internal/api/hardcover"
	"github.com/drallgood/audiobookshelf-hardcover-sync/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const (
	relinkBookID        = int64(432575)
	relinkUserBookID    = int64(789)
	relinkAudioEdition  = int64(456)
	relinkAudioEditionS = "456"
)

// expectExistingUserBookOnEdition wires the lookups findOrCreateUserBookID
// performs for a book the user already has on the given edition.
func expectExistingUserBookOnEdition(svc *Service, hc *MockHardcoverClient, userBookEdition string) {
	hc.On("GetEdition", mock.Anything, relinkAudioEditionS).Return(&models.Edition{
		ID:     relinkAudioEditionS,
		BookID: "432575",
	}, nil).Once()
	svc.findExistingUserBookForBookFunc = func(_ context.Context, bookID int64) (int64, error) {
		if bookID != relinkBookID {
			return 0, nil
		}
		return relinkUserBookID, nil
	}
	hc.On("GetUserBook", mock.Anything, "789").Return(&models.HardcoverBook{
		ID:        "432575",
		EditionID: userBookEdition,
	}, nil).Once()
}

func TestFindOrCreateUserBookID_RelinkMovesTheReadSyncContinues(t *testing.T) {
	started, finished := stringPointer("2026-05-01"), stringPointer("2026-06-01")
	open := func(id int64, edition *int64, seconds *int) hardcover.UserBookRead {
		return hardcover.UserBookRead{ID: id, UserBookID: 789, EditionID: edition, StartedAt: started, ProgressSeconds: seconds}
	}
	oldEdition, target := int64Pointer(111), int64Pointer(456)
	for _, tt := range []struct {
		name  string
		reads []hardcover.UserBookRead
		moved int64 // ID of the read that must move, or zero
	}{
		{name: "open read on the old edition", reads: []hardcover.UserBookRead{open(1, oldEdition, intPointer(1200))}, moved: 1},
		{name: "open read without an edition", reads: []hardcover.UserBookRead{open(1, nil, intPointer(1200))}, moved: 1},
		{name: "blank open read", reads: []hardcover.UserBookRead{open(1, nil, nil)}, moved: 1},
		{name: "finished reads", reads: []hardcover.UserBookRead{
			{ID: 1, UserBookID: 789, EditionID: oldEdition, StartedAt: started, FinishedAt: finished, ProgressSeconds: intPointer(36000)},
			{ID: 2, UserBookID: 789, StartedAt: started, FinishedAt: finished},
		}},
		{name: "reads with pages", reads: []hardcover.UserBookRead{
			{ID: 1, UserBookID: 789, EditionID: oldEdition, StartedAt: started, ProgressPages: intPointer(120)},
			{ID: 2, UserBookID: 789, StartedAt: started, ProgressPages: intPointer(80)},
			{ID: 3, UserBookID: 789, EditionID: oldEdition, ProgressSeconds: intPointer(600), ProgressPages: intPointer(10)},
		}},
		{name: "read with only a progress fraction", reads: []hardcover.UserBookRead{
			{ID: 1, UserBookID: 789, EditionID: oldEdition, StartedAt: started, Progress: 40},
		}},
		{name: "open read already on the target", reads: []hardcover.UserBookRead{
			open(1, oldEdition, intPointer(5000)), open(2, target, intPointer(60)),
		}},
		{name: "finished read on the target", reads: []hardcover.UserBookRead{
			open(1, oldEdition, intPointer(60)),
			{ID: 2, UserBookID: 789, EditionID: target, StartedAt: started, FinishedAt: finished},
		}},
		{name: "open read on a third edition", reads: []hardcover.UserBookRead{open(1, int64Pointer(222), intPointer(1200))}},
		{name: "only the furthest of several", reads: []hardcover.UserBookRead{
			open(1, nil, intPointer(100)), open(2, oldEdition, intPointer(900)), open(3, oldEdition, intPointer(500)),
			open(5, int64Pointer(222), intPointer(7000)),
			{ID: 4, UserBookID: 789, EditionID: oldEdition, ProgressSeconds: intPointer(5000), ProgressPages: intPointer(10)},
		}, moved: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, hc := createTestService()
			expectExistingUserBookOnEdition(svc, hc, "111")
			want := append([]hardcover.UserBookRead(nil), tt.reads...)
			for i := range want {
				if want[i].ID == tt.moved {
					want[i].EditionID = target
				}
			}
			replaceReadsOnUpdate(hc, relinkUserBookID, tt.reads)
			hc.On("UpdateUserBookEdition", mock.Anything, int(relinkUserBookID), int(relinkAudioEdition)).Run(func(mock.Arguments) {
				assert.Equal(t, want, tt.reads, "the read must be moved before the user book")
			}).Return(nil).Once()

			userBookID, err := svc.findOrCreateUserBookID(context.Background(), relinkAudioEditionS, "IN_PROGRESS")

			require.NoError(t, err)
			assert.Equal(t, relinkUserBookID, userBookID)
			assert.Equal(t, want, tt.reads)
			if tt.moved == 0 {
				hc.AssertNotCalled(t, "UpdateUserBookRead", mock.Anything, mock.Anything)
			} else {
				hc.AssertNumberOfCalls(t, "UpdateUserBookRead", 1)
			}
			hc.AssertNumberOfCalls(t, "UpdateUserBookEdition", 1)
		})
	}
}

// Whatever step of a relink fails, the next run completes it. Only a failed
// mutation may count as a sign that the matched edition is gone.
func TestFindOrCreateUserBookID_FailedRelinkIsCompletedByTheNextRun(t *testing.T) {
	unavailable := errors.New("hardcover unavailable")
	for _, tt := range []struct {
		name                          string
		lookupErr, moveErr, relinkErr error
		wantMoves, wantRelinks        int // calls over both runs
	}{
		{name: "lookup fails", lookupErr: unavailable, wantMoves: 1, wantRelinks: 1},
		{name: "move fails", moveErr: unavailable, wantMoves: 2, wantRelinks: 1},
		{name: "move canceled", moveErr: context.Canceled, wantMoves: 2, wantRelinks: 1},
		{name: "user book relink fails after the move", relinkErr: unavailable, wantMoves: 1, wantRelinks: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, hc := createTestService()
			wantErr := tt.relinkErr
			if tt.lookupErr != nil {
				wantErr = tt.lookupErr
				hc.On("GetUserBookReads", mock.Anything, mock.Anything).Return([]hardcover.UserBookRead(nil), tt.lookupErr).Once()
			}
			if tt.moveErr != nil {
				wantErr = tt.moveErr
				hc.On("UpdateUserBookRead", mock.Anything, mock.Anything).Return(false, tt.moveErr).Once()
			}
			if tt.relinkErr != nil {
				hc.On("UpdateUserBookEdition", mock.Anything, int(relinkUserBookID), int(relinkAudioEdition)).Return(tt.relinkErr).Once()
			}
			reads := []hardcover.UserBookRead{{ID: 1, UserBookID: 789, EditionID: int64Pointer(111), ProgressSeconds: intPointer(100)}}
			replaceReadsOnUpdate(hc, relinkUserBookID, reads)

			expectExistingUserBookOnEdition(svc, hc, "111")
			_, err := svc.findOrCreateUserBookID(context.Background(), relinkAudioEditionS, "IN_PROGRESS")

			require.ErrorIs(t, err, wantErr)
			var mutationErr *editionBoundMutationError
			assert.Equal(t, tt.lookupErr == nil, errors.As(err, &mutationErr))
			if tt.relinkErr == nil {
				hc.AssertNotCalled(t, "UpdateUserBookEdition", mock.Anything, mock.Anything, mock.Anything)
			}

			expectExistingUserBookOnEdition(svc, hc, "111")
			hc.On("UpdateUserBookEdition", mock.Anything, int(relinkUserBookID), int(relinkAudioEdition)).Return(nil).Once()
			userBookID, err := svc.findOrCreateUserBookID(context.Background(), relinkAudioEditionS, "IN_PROGRESS")

			require.NoError(t, err)
			assert.Equal(t, relinkUserBookID, userBookID)
			assert.Equal(t, int64Pointer(456), reads[0].EditionID)
			assert.Equal(t, intPointer(100), reads[0].ProgressSeconds)
			hc.AssertNumberOfCalls(t, "UpdateUserBookRead", tt.wantMoves)
			hc.AssertNumberOfCalls(t, "UpdateUserBookEdition", tt.wantRelinks)
			hc.AssertExpectations(t)
		})
	}
}

func TestFindOrCreateUserBookID_DNFBookIsRelinkedWithoutMovingReads(t *testing.T) {
	for _, preserveDNF := range []bool{true, false} {
		t.Run(fmt.Sprintf("preserve DNF %t", preserveDNF), func(t *testing.T) {
			svc, hc := createTestService()
			svc.config.Sync.PreserveDNF = preserveDNF
			hc.On("GetUserBook", mock.Anything, "789").Return(&models.HardcoverBook{
				ID: "432575", EditionID: "111", BookStatusID: 5,
			}, nil).Once()
			expectExistingUserBookOnEdition(svc, hc, "111")
			hc.On("UpdateUserBookEdition", mock.Anything, int(relinkUserBookID), int(relinkAudioEdition)).Return(nil).Once()
			reads := []hardcover.UserBookRead{{ID: 1, UserBookID: 789, EditionID: int64Pointer(111), ProgressSeconds: intPointer(100)}}
			replaceReadsOnUpdate(hc, relinkUserBookID, reads)

			_, err := svc.findOrCreateUserBookID(context.Background(), relinkAudioEditionS, "IN_PROGRESS")

			require.NoError(t, err)
			hc.AssertNumberOfCalls(t, "UpdateUserBookEdition", 1)
			if preserveDNF {
				hc.AssertNotCalled(t, "UpdateUserBookRead", mock.Anything, mock.Anything)
			} else {
				hc.AssertNumberOfCalls(t, "UpdateUserBookRead", 1)
			}
		})
	}
}

// newRelinkSync returns a service whose user book 300 sits on print edition 201
// while the Audiobookshelf item matches edition 200, and a client that hands
// out the reads as they were before the relink together with the user book.
func newRelinkSync(t *testing.T, reads []hardcover.UserBookRead) (*Service, *MockHardcoverClient) {
	t.Helper()
	svc, hc := createTestService()
	svc.config.Sync.SyncOwned = false
	svc.hardcover = &userBookWithReadsClient{
		MockHardcoverClient: hc,
		editionID:           "201",
		reads:               append([]hardcover.UserBookRead(nil), reads...),
	}
	svc.findExistingUserBookForBookFunc = func(context.Context, int64) (int64, error) { return 300, nil }
	hc.On("SearchBookByASIN", mock.Anything, "B0RELINK01").Return(&models.HardcoverBook{ID: "100", EditionID: "200"}, nil).Once()
	hc.On("GetEdition", mock.Anything, "200").Return(&models.Edition{ID: "200", BookID: "100"}, nil).Maybe()
	hc.On("UpdateUserBookEdition", mock.Anything, 300, 200).Return(nil).Once()
	replaceReadsOnUpdate(hc, 300, reads)
	return svc, hc
}

func TestProcessBook_ProgressAfterARelinkContinuesTheMovedRead(t *testing.T) {
	reads := []hardcover.UserBookRead{
		{ID: 400, EditionID: int64Pointer(201), StartedAt: stringPointer("2026-05-01"), ProgressSeconds: intPointer(100)},
	}
	svc, hc := newRelinkSync(t, reads)
	book := toAudiobookshelfBook(createTestBook("relinked-progress", "Relinked", "Author", "B0RELINK01", ""))
	book.Media.Duration = 1000
	book.Progress.CurrentTime = 300

	require.NoError(t, svc.processBook(context.Background(), *book, &models.AudiobookshelfUserProgress{}))

	assert.Equal(t, hardcover.UserBookRead{
		ID: 400, UserBookID: 300, EditionID: int64Pointer(200), StartedAt: stringPointer("2026-05-01"), ProgressSeconds: intPointer(300),
	}, reads[0])
	hc.AssertNotCalled(t, "InsertUserBookRead", mock.Anything, mock.Anything)
	assert.Equal(t, OutcomeSynced, recordedOutcome(svc, book.ID).Outcome)
	hc.AssertExpectations(t)
}

// A finished date still waiting to be restored is repaired before the relink.
// The finished read then stays on the edition it was read on.
func TestProcessBook_RelinkKeepsFinishedHistoryAndItsPendingDateRestoration(t *testing.T) {
	reads := []hardcover.UserBookRead{{
		ID: 400, EditionID: int64Pointer(201), StartedAt: stringPointer("2025-05-01"),
		FinishedAt: stringPointer("2026-10-02"), ProgressPages: intPointer(320),
	}}
	svc, hc := newRelinkSync(t, reads)
	svc.statePath = filepath.Join(t.TempDir(), "state.json")
	hc.On("GetUserBook", mock.Anything, "300").Return(&models.HardcoverBook{ID: "100", EditionID: "201", BookStatusID: 2}, nil).Once()
	hc.On("UpdateUserBookStatus", mock.Anything, hardcover.UpdateUserBookStatusInput{ID: 300, Status: "FINISHED"}).Return(nil).Once()
	book := convertTestBookToModel(createTestFinishedBook("relinked-finished", "Relinked", "Author", "B0RELINK01", ""))
	svc.state.SetFinishedDateRestoration("300", book.ID, map[int64]string{400: "2025-06-01"})

	require.NoError(t, svc.processBook(context.Background(), book, &models.AudiobookshelfUserProgress{}))

	assert.Equal(t, hardcover.UserBookRead{
		ID: 400, UserBookID: 300, EditionID: int64Pointer(201), StartedAt: stringPointer("2025-05-01"),
		FinishedAt: stringPointer("2025-06-01"), ProgressPages: intPointer(320),
	}, reads[0])
	assert.False(t, svc.state.HasFinishedDateRestoration(book.ID))
	hc.AssertNumberOfCalls(t, "UpdateUserBookRead", 1)
	hc.AssertNotCalled(t, "InsertUserBookRead", mock.Anything, mock.Anything)
	hc.AssertExpectations(t)
}

// With a finished read already on the matched edition, the open read of the
// previous edition is neither moved nor closed; sync starts a read of its own.
func TestProcessBook_RelinkLeavesTheOpenReadWhenTheTargetHasHistory(t *testing.T) {
	reads := []hardcover.UserBookRead{
		{ID: 400, UserBookID: 300, EditionID: int64Pointer(201), StartedAt: stringPointer("2026-05-01"), ProgressSeconds: intPointer(100)},
		{ID: 399, UserBookID: 300, EditionID: int64Pointer(200), StartedAt: stringPointer("2026-04-01"), FinishedAt: stringPointer("2026-06-01"), ProgressSeconds: intPointer(1000)},
	}
	svc, hc := newRelinkSync(t, reads)
	hc.On("InsertUserBookRead", mock.Anything, mock.MatchedBy(func(input hardcover.InsertUserBookReadInput) bool {
		return input.UserBookID == 300 && input.DatesRead.EditionID != nil && *input.DatesRead.EditionID == 200 &&
			input.DatesRead.ProgressSeconds != nil && *input.DatesRead.ProgressSeconds == 300
	})).Return(401, nil).Once()
	book := toAudiobookshelfBook(createTestBook("relinked-target-history", "Relinked", "Author", "B0RELINK01", ""))
	book.Media.Duration = 1000
	book.Progress.CurrentTime = 300

	require.NoError(t, svc.processBook(context.Background(), *book, &models.AudiobookshelfUserProgress{}))

	hc.AssertNotCalled(t, "UpdateUserBookRead", mock.Anything, mock.Anything)
	hc.AssertNumberOfCalls(t, "UpdateUserBookEdition", 1)
	hc.AssertNumberOfCalls(t, "InsertUserBookRead", 1)
	assert.Equal(t, OutcomeSynced, recordedOutcome(svc, book.ID).Outcome)
}

// Finishing the audiobook closes the open read wherever it is. A page-tracked
// one keeps its print edition and its page count.
func TestProcessBook_FinishAfterARelinkKeepsAPageTrackedReadOnItsEdition(t *testing.T) {
	reads := []hardcover.UserBookRead{{
		ID: 400, UserBookID: 300, EditionID: int64Pointer(201), StartedAt: stringPointer("2025-05-01"), ProgressPages: intPointer(120),
	}}
	svc, hc := newRelinkSync(t, reads)
	svc.statePath = filepath.Join(t.TempDir(), "state.json")
	hc.On("UpdateUserBookStatus", mock.Anything, hardcover.UpdateUserBookStatusInput{ID: 300, Status: "FINISHED"}).Return(nil).Once()
	book := convertTestBookToModel(createTestFinishedBook("relinked-pages", "Relinked", "Author", "B0RELINK01", ""))

	require.NoError(t, svc.processBook(context.Background(), book, &models.AudiobookshelfUserProgress{}))

	assert.NotNil(t, reads[0].FinishedAt)
	assert.Equal(t, int64Pointer(201), reads[0].EditionID)
	assert.Equal(t, stringPointer("2025-05-01"), reads[0].StartedAt)
	assert.Equal(t, intPointer(120), reads[0].ProgressPages)
	hc.AssertNumberOfCalls(t, "UpdateUserBookRead", 1)
	hc.AssertExpectations(t)
}

// Finished print history must not make the open audio read look like a stale
// reread that has to be closed.
func TestProcessBook_RelinkDoesNotTurnPrintHistoryIntoAReread(t *testing.T) {
	history := hardcover.UserBookRead{
		ID: 399, UserBookID: 300, EditionID: int64Pointer(201), StartedAt: stringPointer("2026-04-01"),
		FinishedAt: stringPointer("2026-06-01"),
	}
	reads := []hardcover.UserBookRead{
		{ID: 400, UserBookID: 300, StartedAt: stringPointer("2026-05-01"), ProgressSeconds: intPointer(100)},
		history,
	}
	svc, hc := newRelinkSync(t, reads)
	book := toAudiobookshelfBook(createTestBook("relinked-history", "Relinked", "Author", "B0RELINK01", ""))
	book.Media.Duration = 1000
	book.Progress.CurrentTime = 300

	require.NoError(t, svc.processBook(context.Background(), *book, &models.AudiobookshelfUserProgress{}))

	assert.Equal(t, []hardcover.UserBookRead{
		{ID: 400, UserBookID: 300, EditionID: int64Pointer(200), StartedAt: stringPointer("2026-05-01"), ProgressSeconds: intPointer(300)},
		history,
	}, reads)
	hc.AssertNotCalled(t, "InsertUserBookRead", mock.Anything, mock.Anything)
	hc.AssertExpectations(t)
}

func TestFindOrCreateUserBookID_ReadsAreLeftAloneWithoutARelink(t *testing.T) {
	for _, tt := range []struct {
		name            string
		userBookEdition string
		dryRun          bool
	}{
		{name: "user book already on requested edition", userBookEdition: relinkAudioEditionS},
		{name: "dry run", userBookEdition: "111", dryRun: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, hc := createTestService()
			svc.config.Sync.DryRun = tt.dryRun
			expectExistingUserBookOnEdition(svc, hc, tt.userBookEdition)

			userBookID, err := svc.findOrCreateUserBookID(context.Background(), relinkAudioEditionS, "IN_PROGRESS")

			require.NoError(t, err)
			assert.Equal(t, relinkUserBookID, userBookID)
			hc.AssertExpectations(t)
			hc.AssertNotCalled(t, "GetUserBookReads", mock.Anything, mock.Anything)
			hc.AssertNotCalled(t, "UpdateUserBookRead", mock.Anything, mock.Anything)
			hc.AssertNotCalled(t, "UpdateUserBookEdition", mock.Anything, mock.Anything, mock.Anything)
		})
	}
}
