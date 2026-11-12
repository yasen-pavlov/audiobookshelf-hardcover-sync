package sync

import (
	"context"
	"errors"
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
	relinkPrintEdition  = int64(111)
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

func readUpdate(id int64, object map[string]interface{}) interface{} {
	return mock.MatchedBy(func(input hardcover.UpdateUserBookReadInput) bool {
		return input.ID == id && assert.ObjectsAreEqual(object, input.Object)
	})
}

func TestFindOrCreateUserBookID_RelinkMovesExistingReadsToRequestedEdition(t *testing.T) {
	svc, hc := createTestService()
	expectExistingUserBookOnEdition(svc, hc, "111")
	hc.On("UpdateUserBookEdition", mock.Anything, int(relinkUserBookID), int(relinkAudioEdition)).Return(nil).Once()

	printEdition, audioEdition := relinkPrintEdition, relinkAudioEdition
	activeStarted, activeSeconds := "2026-05-01", 1200
	oldStarted, oldFinished, oldSeconds := "2025-01-02", "2025-01-20", 36000
	hc.On("GetUserBookReads", mock.Anything, hardcover.GetUserBookReadsInput{UserBookID: relinkUserBookID}).
		Return([]hardcover.UserBookRead{
			{ID: 1, EditionID: &printEdition, StartedAt: &activeStarted, ProgressSeconds: &activeSeconds},
			{ID: 2, EditionID: nil, StartedAt: &oldStarted, FinishedAt: &oldFinished, ProgressSeconds: &oldSeconds},
			{ID: 3, EditionID: &audioEdition, StartedAt: &oldStarted, FinishedAt: &oldFinished},
		}, nil).Once()

	// The mutation replaces the read, so each moved read must carry its own
	// dates and progress along with the new edition.
	hc.On("UpdateUserBookRead", mock.Anything, readUpdate(1, map[string]interface{}{
		"edition_id":       relinkAudioEdition,
		"started_at":       activeStarted,
		"progress_seconds": activeSeconds,
	})).Return(true, nil).Once()
	hc.On("UpdateUserBookRead", mock.Anything, readUpdate(2, map[string]interface{}{
		"edition_id":       relinkAudioEdition,
		"started_at":       oldStarted,
		"finished_at":      oldFinished,
		"progress_seconds": oldSeconds,
	})).Return(true, nil).Once()

	userBookID, err := svc.findOrCreateUserBookID(context.Background(), relinkAudioEditionS, "IN_PROGRESS")

	require.NoError(t, err)
	assert.Equal(t, relinkUserBookID, userBookID)
	hc.AssertExpectations(t)
	hc.AssertNumberOfCalls(t, "UpdateUserBookRead", 2)
}

func TestFindOrCreateUserBookID_RelinkContinuesWhenAReadCannotBeMoved(t *testing.T) {
	svc, hc := createTestService()
	expectExistingUserBookOnEdition(svc, hc, "111")
	hc.On("UpdateUserBookEdition", mock.Anything, int(relinkUserBookID), int(relinkAudioEdition)).Return(nil).Once()

	printEdition := relinkPrintEdition
	hc.On("GetUserBookReads", mock.Anything, hardcover.GetUserBookReadsInput{UserBookID: relinkUserBookID}).
		Return([]hardcover.UserBookRead{
			{ID: 1, EditionID: &printEdition},
			{ID: 2, EditionID: &printEdition},
		}, nil).Once()
	hc.On("UpdateUserBookRead", mock.Anything, readUpdate(1, map[string]interface{}{
		"edition_id": relinkAudioEdition,
	})).Return(false, errors.New("hardcover unavailable")).Once()
	hc.On("UpdateUserBookRead", mock.Anything, readUpdate(2, map[string]interface{}{
		"edition_id": relinkAudioEdition,
	})).Return(true, nil).Once()

	userBookID, err := svc.findOrCreateUserBookID(context.Background(), relinkAudioEditionS, "IN_PROGRESS")

	require.NoError(t, err)
	assert.Equal(t, relinkUserBookID, userBookID)
	hc.AssertExpectations(t)
}

func TestFindOrCreateUserBookID_ReadsAreLeftAloneWithoutASuccessfulRelink(t *testing.T) {
	for _, tt := range []struct {
		name            string
		userBookEdition string
		dryRun          bool
		relinkErr       error
		expectRelink    bool
	}{
		{name: "user book already on requested edition", userBookEdition: relinkAudioEditionS},
		{name: "dry run", userBookEdition: "111", dryRun: true},
		{name: "relink rejected", userBookEdition: "111", relinkErr: errors.New("relink rejected"), expectRelink: true},
		{name: "reads cannot be listed", userBookEdition: "111", expectRelink: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, hc := createTestService()
			svc.config.Sync.DryRun = tt.dryRun
			expectExistingUserBookOnEdition(svc, hc, tt.userBookEdition)
			if tt.expectRelink {
				hc.On("UpdateUserBookEdition", mock.Anything, int(relinkUserBookID), int(relinkAudioEdition)).
					Return(tt.relinkErr).Once()
				if tt.relinkErr == nil {
					hc.On("GetUserBookReads", mock.Anything, hardcover.GetUserBookReadsInput{UserBookID: relinkUserBookID}).
						Return(nil, errors.New("hardcover unavailable")).Once()
				}
			}

			userBookID, err := svc.findOrCreateUserBookID(context.Background(), relinkAudioEditionS, "IN_PROGRESS")

			require.NoError(t, err)
			assert.Equal(t, relinkUserBookID, userBookID)
			hc.AssertExpectations(t)
			hc.AssertNotCalled(t, "UpdateUserBookRead", mock.Anything, mock.Anything)
			if !tt.expectRelink {
				hc.AssertNotCalled(t, "UpdateUserBookEdition", mock.Anything, mock.Anything, mock.Anything)
				hc.AssertNotCalled(t, "GetUserBookReads", mock.Anything, mock.Anything)
			}
		})
	}
}
