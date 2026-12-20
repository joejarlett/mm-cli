package google

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"mm-cli/internal/wire"
)

const tasksBase = "https://tasks.googleapis.com/tasks/v1"

type taskList struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

func (c *Client) taskLists(ctx context.Context) ([]taskList, error) {
	var r struct {
		Items []taskList `json:"items"`
	}
	err := c.get(ctx, tasksBase+"/users/@me/lists", url.Values{"maxResults": {"100"}}, &r)
	return r.Items, err
}

func tasksURL(list string) string { return tasksBase + "/lists/" + url.PathEscape(list) + "/tasks" }

// Tasks returns what is still to do: due within `days`, or everything.
func (c *Client) Tasks(ctx context.Context, days int, all bool) (*wire.HubTasksListResp, error) {
	lists, err := c.taskLists(ctx)
	if err != nil {
		return nil, err
	}
	if days <= 0 {
		days = 7
	}
	q := url.Values{"showCompleted": {"false"}, "maxResults": {"100"}}
	if !all {
		q.Set("dueMax", time.Now().AddDate(0, 0, min(days, 90)).UTC().Format(time.RFC3339))
	}
	out := &wire.HubTasksListResp{Groups: make([]wire.HubTasksGroup, len(lists)), AccountSlug: &c.email}
	errs := make([]error, len(lists))
	var wg sync.WaitGroup
	for i, l := range lists {
		wg.Go(func() {
			var r struct {
				Items []wire.HubTasksTask `json:"items"`
			}
			errs[i] = c.get(ctx, tasksURL(l.ID), q, &r)
			if r.Items == nil {
				r.Items = []wire.HubTasksTask{}
			}
			out.Groups[i] = wire.HubTasksGroup{ListID: l.ID, ListTitle: l.Title, Tasks: r.Items}
		})
	}
	wg.Wait()
	return out, errors.Join(errs...)
}

// NewTask goes in the list named by ListID, else by ListTitle, else the first.
type NewTask struct {
	Title, Notes, Due, ListID, ListTitle string // Due is YYYY-MM-DD: Google keeps no time of day
}

func (c *Client) AddTask(ctx context.Context, n NewTask) (*wire.HubTasksAddResp, error) {
	lists, err := c.taskLists(ctx)
	if err != nil {
		return nil, err
	}
	var in *taskList
	titles := make([]string, len(lists))
	for i, l := range lists {
		titles[i] = l.Title
		hit := i == 0
		if n.ListID != "" {
			hit = l.ID == n.ListID
		} else if n.ListTitle != "" {
			hit = strings.EqualFold(l.Title, strings.TrimSpace(n.ListTitle))
		}
		if hit && in == nil {
			in = &lists[i]
		}
	}
	if in == nil {
		return nil, fmt.Errorf("no such task list. Pick one of: %s", strings.Join(titles, ", "))
	}
	body := map[string]string{"title": n.Title, "status": "needsAction"}
	if n.Notes != "" {
		body["notes"] = strings.TrimSpace(n.Notes)
	}
	if n.Due != "" {
		body["due"] = n.Due + "T00:00:00.000Z"
	}
	var t wire.HubTasksTask
	if err := c.call(ctx, http.MethodPost, tasksURL(in.ID), body, &t); err != nil {
		return nil, err
	}
	return &wire.HubTasksAddResp{ID: t.ID, ListID: in.ID, ListTitle: in.Title}, nil
}

func (c *Client) CompleteTask(ctx context.Context, list, task string) (*wire.HubTasksCompleteResp, error) {
	var t wire.HubTasksTask
	err := c.call(ctx, http.MethodPatch, tasksURL(list)+"/"+url.PathEscape(task), map[string]string{"status": "completed"}, &t)
	return &wire.HubTasksCompleteResp{OK: err == nil && t.Status == "completed"}, err
}
