// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import "net/http"

func (a *App) saveLayout(w http.ResponseWriter, r *http.Request) {
	width := r.PostForm.Get("page_width")
	if len(r.PostForm["page_width"]) != 1 || (width != "standard" && width != "wide" && width != "full") {
		a.bad(w, r, "Choose a page width.")
		return
	}
	if _, err := a.Store.DB.ExecContext(r.Context(), `INSERT INTO reader_layouts(user_id,page_width)
SELECT id,? FROM users WHERE id=? AND suspended=0 AND join_nonce IS NULL
ON CONFLICT(user_id) DO UPDATE SET page_width=excluded.page_width`, width, current(r).User.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	target := "/account?notice=layout#display-settings"
	if shelf := readingList(r.PostForm.Get("return_to")); shelf != nil {
		q := shelf.Query()
		q.Set("notice", "layout")
		shelf.RawQuery = q.Encode()
		target = shelf.String()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}
