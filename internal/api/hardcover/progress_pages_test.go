package hardcover

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An update replaces the read, so a page count the client does not request, or
// does not send back, is lost.
func TestClient_ReadPagesAreRequestedAndDecoded(t *testing.T) {
	const read = `{"id":400,"user_book_id":300,"progress":40,"progress_seconds":null,"progress_pages":120,"started_at":"2026-01-02","finished_at":null,"edition_id":201}`
	for _, tt := range []struct {
		name     string
		response string
		fetch    func(*Client) ([]UserBookRead, error)
	}{
		{
			name:     "all reads",
			response: `{"data":{"user_book_reads":[` + read + `]}}`,
			fetch: func(c *Client) ([]UserBookRead, error) {
				return c.GetUserBookReads(context.Background(), GetUserBookReadsInput{UserBookID: 300})
			},
		},
		{
			name:     "unfinished reads",
			response: `{"data":{"user_book_reads":[` + read + `]}}`,
			fetch: func(c *Client) ([]UserBookRead, error) {
				return c.GetUserBookReads(context.Background(), GetUserBookReadsInput{UserBookID: 300, Status: "unfinished"})
			},
		},
		{
			name:     "with the user book",
			response: `{"data":{"user_books":[{"id":300,"book_id":100,"status_id":2,"book":{"id":100},"edition_id":201,"edition":{"id":201},"user_book_reads":[` + read + `]}]}}`,
			fetch: func(c *Client) ([]UserBookRead, error) {
				_, reads, err := c.GetUserBookWithReads(context.Background(), "300")
				return reads, err
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var query string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Query string `json:"query"`
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
				query = request.Query
				_, _ = w.Write([]byte(tt.response))
			}))
			defer server.Close()

			reads, err := tt.fetch(CreateTestClient(server))

			require.NoError(t, err)
			assert.Contains(t, query, "progress_pages")
			require.Len(t, reads, 1)
			require.NotNil(t, reads[0].ProgressPages)
			assert.Equal(t, 120, *reads[0].ProgressPages)
			assert.Nil(t, reads[0].ProgressSeconds)
		})
	}
}

func TestClient_UpdateUserBookReadSendsPagesOnlyWhenGiven(t *testing.T) {
	for _, tt := range []struct {
		name   string
		object map[string]interface{}
		want   map[string]interface{}
	}{
		{
			name:   "page-tracked read",
			object: map[string]interface{}{"edition_id": int64(201), "progress_pages": 120},
			want:   map[string]interface{}{"edition_id": float64(201), "progress_pages": float64(120)},
		},
		{
			name:   "read without pages",
			object: map[string]interface{}{"progress_seconds": 300},
			want:   map[string]interface{}{"progress_seconds": float64(300)},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var sent map[string]interface{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Variables struct {
						Object map[string]interface{} `json:"object"`
					} `json:"variables"`
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
				sent = request.Variables.Object
				_, _ = w.Write([]byte(`{"data":{"update_user_book_read":{"id":400,"error":null}}}`))
			}))
			defer server.Close()

			_, err := CreateTestClient(server).UpdateUserBookRead(context.Background(), UpdateUserBookReadInput{ID: 400, Object: tt.object})

			require.NoError(t, err)
			assert.Equal(t, tt.want, sent)
		})
	}
}
