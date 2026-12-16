package web

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"anthology-dav/auth"
	"anthology-dav/providers"
	"anthology-dav/youtube"
)

const youtubeHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="theme-color" content="#111318"><title>Atlas YouTube</title>
<style>
:root{color-scheme:dark;--bg:#101114;--panel:#1b1c20;--muted:#a6a7ad;--line:#303137;--red:#f15c5c;--text:#f4f4f5}*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font:15px/1.45 Inter,system-ui,sans-serif}button,input{font:inherit}button{cursor:pointer;color:inherit}.top{height:68px;position:sticky;top:0;z-index:4;display:flex;align-items:center;gap:18px;padding:0 4vw;background:#101114ed;border-bottom:1px solid var(--line);backdrop-filter:blur(14px)}.brand{font-size:20px;font-weight:800;letter-spacing:-.7px;white-space:nowrap}.brand b{color:var(--red)}.search{display:flex;max-width:650px;width:100%;margin:auto}.search input,.field{background:#202126;border:1px solid #42434b;color:var(--text);border-radius:24px 0 0 24px;padding:12px 18px;min-width:0;outline:none}.search input{flex:1}.search button,.primary{background:#303137;border:1px solid #4a4b53;padding:0 22px;border-radius:0 24px 24px 0}.profile{margin-left:auto;display:flex;gap:8px;align-items:center}.profile select{max-width:150px;background:var(--panel);color:var(--text);border:1px solid var(--line);border-radius:20px;padding:9px}.profile button,.ghost{border:1px solid var(--line);background:var(--panel);border-radius:20px;padding:9px 14px}.layout{display:grid;grid-template-columns:210px minmax(0,1fr);max-width:1600px;margin:auto}.side{position:sticky;top:68px;height:calc(100vh - 68px);padding:18px 12px;border-right:1px solid var(--line)}.side button{width:100%;display:flex;align-items:center;gap:14px;background:none;border:0;padding:13px 16px;border-radius:12px;text-align:left;color:var(--muted)}.side button.active,.side button:hover{background:#25262b;color:var(--text)}main{padding:24px 3vw 70px;min-width:0}.title-row{display:flex;align-items:center;justify-content:space-between;gap:16px;margin-bottom:16px}.title-row h1{font-size:24px;margin:0}.hint{color:var(--muted);font-size:13px}.grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(220px,1fr));gap:20px 16px}.card{min-width:0}.thumb{width:100%;aspect-ratio:16/9;object-fit:cover;border-radius:13px;background:#25262b;cursor:pointer}.card h3{font-size:14px;line-height:1.35;margin:9px 0 3px;cursor:pointer}.card .meta{color:var(--muted);font-size:12px}.actions{display:flex;gap:7px;margin-top:9px}.actions button{font-size:12px;background:#25262b;border:1px solid var(--line);border-radius:20px;padding:6px 10px}.row{display:flex;gap:8px;flex-wrap:wrap}.row .field{border-radius:10px}.row button{border-radius:10px;padding:9px 14px}.empty{border:1px dashed #44464e;border-radius:16px;padding:32px;color:var(--muted);text-align:center}.notice{border:1px solid #634444;background:#311f20;color:#ffdede;padding:12px 16px;border-radius:12px;margin-bottom:18px}.hide{display:none!important}.player{position:fixed;inset:0;z-index:10;background:#000e;display:grid;place-items:center;padding:22px}.playerbox{width:min(1050px,100%);background:#16171a;border-radius:16px;overflow:hidden}.playerhead{display:flex;justify-content:space-between;align-items:center;padding:12px 16px}.player iframe{display:block;width:100%;aspect-ratio:16/9;border:0}.close{border:0;background:#292a30;border-radius:50%;width:36px;height:36px}.small{font-size:12px;color:var(--muted);margin-top:10px}.channel-form{display:flex;gap:8px;flex-wrap:wrap;margin:12px 0 22px}.channel-form input{border-radius:9px}.back{color:var(--muted);text-decoration:none;font-size:13px}@media(max-width:760px){.top{gap:8px;padding:0 12px}.brand{font-size:16px}.search input{padding:10px}.search button{padding:0 13px}.profile select{max-width:95px}.profile button{display:none}.layout{display:block}.side{position:sticky;top:68px;z-index:3;display:flex;width:100%;height:auto;overflow:auto;padding:5px 8px;background:#141519;border-right:0;border-bottom:1px solid var(--line)}.side button{white-space:nowrap;width:auto;padding:9px 12px}main{padding:20px 14px}.grid{grid-template-columns:repeat(auto-fill,minmax(155px,1fr));gap:15px 10px}}
</style></head><body>
<header class="top"><a class="brand" href="/">ATLAS <b>YOUTUBE</b></a><form class="search" id="searchForm"><input id="query" placeholder="Search YouTube" aria-label="Search YouTube"><button>Search</button></form><div class="profile"><select id="profileSelect" aria-label="Profile"></select><button onclick="addProfile()">＋ Profile</button></div></header>
<div class="layout"><nav class="side" id="nav"><button data-view="home" class="active">⌂ Home</button><button data-view="subscriptions">▤ Subscriptions</button><button data-view="recommendations">✦ For you</button><button data-view="watch-later">◷ Watch later</button><button data-view="history">◴ History</button></nav><main><div id="notice" class="notice hide"></div><div class="title-row"><div><h1 id="pageTitle">Home</h1><div class="hint" id="pageHint">Local profile · no Google login/cookies · privacy-enhanced YouTube player.</div></div><a class="back" href="/">← Atlas</a></div><section id="channelTools" class="hide"><h3>Follow a channel</h3><div class="channel-form"><input class="field" id="channelId" placeholder="YouTube channel ID (UC…)"><input class="field" id="channelName" placeholder="Channel name"><button class="primary" onclick="followChannel()">Follow</button></div><div class="small">Uses public channel uploads. Google account subscriptions are not imported.</div></section><div id="results" class="grid"></div><div id="empty" class="empty hide"></div></main></div>
<div id="player" class="player hide" onclick="if(event.target===this)closePlayer()"><div class="playerbox"><div class="playerhead"><strong id="playingTitle"></strong><div class="row"><a id="openYoutube" class="back" target="_blank" rel="noopener noreferrer">Open on YouTube</a><button class="close" onclick="closePlayer()">×</button></div></div><iframe id="frame" allow="accelerometer; autoplay; clipboard-write; encrypted-media; gyroscope; picture-in-picture; web-share" allowfullscreen referrerpolicy="strict-origin-when-cross-origin"></iframe></div></div>
<script>
const $=id=>document.getElementById(id);let profileId='default',profileList=[],currentView='home',lastResults=[];
async function api(path,opts={}){const r=await fetch('/api/youtube/'+path,{...opts,headers:{'Content-Type':'application/json',...(opts.headers||{})}});let data={};try{data=await r.json()}catch{}if(!r.ok)throw Error(data.error||('Request failed ('+r.status+')'));return data}
function msg(s){$('notice').textContent=s;$('notice').classList.remove('hide');setTimeout(()=>$('notice').classList.add('hide'),4500)}
function esc(s){return String(s||'').replace(/[&<>"']/g,function(c){return c==='&'?'&amp;':c==='<'?'&lt;':c==='>'?'&gt;':c==='"'?'&quot;':'&#39;'})}
async function loadProfiles(){profileList=await api('profiles');$('profileSelect').innerHTML=profileList.map(p=>'<option value="'+esc(p.id)+'">'+esc(p.name)+'</option>').join('');let saved=localStorage.getItem('atlas-yt-profile');if(profileList.some(p=>p.id===saved))profileId=saved;$('profileSelect').value=profileId;await loadView()}
$('profileSelect').onchange=()=>{profileId=$('profileSelect').value;localStorage.setItem('atlas-yt-profile',profileId);loadView()};
$('nav').onclick=e=>{let b=e.target.closest('button[data-view]');if(!b)return;currentView=b.dataset.view;document.querySelectorAll('#nav button').forEach(x=>x.classList.toggle('active',x===b));$('channelTools').classList.toggle('hide',currentView!=='subscriptions');loadView()};
$('searchForm').onsubmit=async e=>{e.preventDefault();let q=$('query').value.trim();if(!q)return;currentView='search';document.querySelectorAll('#nav button').forEach(x=>x.classList.remove('active'));$('channelTools').classList.add('hide');$('pageTitle').textContent='Search: '+q;$('pageHint').textContent='Search results from YouTube';showEmpty('Searching…');try{let data=await api('search?q='+encodeURIComponent(q));render(data)}catch(e){showEmpty(e.message)}};
async function loadView(){const names={home:['Home','Latest uploads from your followed channels'],subscriptions:['Subscriptions','Manage channels followed by this local profile'],recommendations:['For you','Local picks from channels in this profile; not Google’s recommendation feed'],history:['History','Recently opened videos'], 'watch-later':['Watch later','Saved videos for this profile']};let [title,hint]=names[currentView]||names.home;$('pageTitle').textContent=title;$('pageHint').textContent=hint;$('channelTools').classList.toggle('hide',currentView!=='subscriptions');showEmpty('Loading…');try{let data=await api('library?profile='+encodeURIComponent(profileId)+'&kind='+encodeURIComponent(currentView));render(data)}catch(e){showEmpty(e.message)}}
function showEmpty(text){$('results').innerHTML='';$('empty').textContent=text;$('empty').classList.remove('hide')}
function render(items){lastResults=items||[];$('results').innerHTML='';$('empty').classList.toggle('hide',lastResults.length>0);if(!lastResults.length){$('empty').textContent=currentView==='subscriptions'?'No followed channels yet. Add a channel ID above.':'Nothing here yet.';return}if(currentView==='subscriptions'){$('results').innerHTML=lastResults.map((c,i)=>'<article class="card"><div class="empty" style="padding:20px"><strong>'+esc(c.name)+'</strong><div class="small">'+esc(c.id)+'</div><div class="actions" style="justify-content:center"><button onclick="unfollow('+i+')">Unfollow</button></div></div></article>').join('');return}$('results').innerHTML=lastResults.map((v,i)=>'<article class="card"><img class="thumb" loading="lazy" src="'+esc(v.thumbnail||('https://i.ytimg.com/vi/'+encodeURIComponent(v.id)+'/hqdefault.jpg'))+'" onclick="playAt('+i+')"><h3 onclick="playAt('+i+')">'+esc(v.title)+'</h3><div class="meta">'+esc(v.channel||'YouTube')+(v.duration?' · '+esc(v.duration):'')+'</div><div class="actions"><button onclick="saveLater('+i+')">＋ Watch later</button>'+(v.channel_id?'<button onclick="followFromVideo('+i+')">＋ Follow</button>':'')+(currentView==='watch-later'?'<button onclick="removeLater('+i+')">Remove</button>':'')+'</div></article>').join('')}
function playAt(i){let v=lastResults[i];if(!v)return;$('playingTitle').textContent=v.title;$('openYoutube').href='https://www.youtube.com/watch?v='+encodeURIComponent(v.id);$('frame').src='https://www.youtube-nocookie.com/embed/'+encodeURIComponent(v.id)+'?autoplay=1';$('player').classList.remove('hide');api('history',{method:'POST',body:JSON.stringify({profile_id:profileId,video:v})}).catch(()=>{});}
function closePlayer(){$('frame').src='';$('player').classList.add('hide');if(currentView==='history')loadView()}
async function saveLater(i){try{await api('watch-later',{method:'POST',body:JSON.stringify({profile_id:profileId,video:lastResults[i]})});msg('Saved to Watch later')}catch(e){msg(e.message)}}
async function removeLater(i){try{await api('watch-later/'+encodeURIComponent(lastResults[i].id)+'?profile='+encodeURIComponent(profileId),{method:'DELETE'});loadView()}catch(e){msg(e.message)}}
async function followChannel(){try{await api('subscriptions',{method:'POST',body:JSON.stringify({profile_id:profileId,channel_id:$('channelId').value,channel_name:$('channelName').value})});$('channelId').value='';$('channelName').value='';msg('Channel followed');loadView()}catch(e){msg(e.message)}}
async function unfollow(i){try{await api('subscriptions/'+encodeURIComponent(lastResults[i].id)+'?profile='+encodeURIComponent(profileId),{method:'DELETE'});loadView()}catch(e){msg(e.message)}}
async function followFromVideo(i){let v=lastResults[i];if(!v||!v.channel_id)return;try{await api('subscriptions',{method:'POST',body:JSON.stringify({profile_id:profileId,channel_id:v.channel_id,channel_name:v.channel||v.channel_id})});msg('Channel followed')}catch(e){msg(e.message)}}
async function addProfile(){let name=prompt('Name this local YouTube profile');if(!name)return;try{let p=await api('profiles',{method:'POST',body:JSON.stringify({name})});profileId=p.id;localStorage.setItem('atlas-yt-profile',profileId);await loadProfiles()}catch(e){msg(e.message)}}
loadProfiles().catch(e=>showEmpty(e.message));
</script></body></html>`

type ytFeed struct {
	Entries []struct {
		VideoID   string    `xml:"videoId"`
		ChannelID string    `xml:"channelId"`
		Title     string    `xml:"title"`
		Published time.Time `xml:"published"`
		Author    struct {
			Name string `xml:"name"`
		} `xml:"author"`
	} `xml:"entry"`
}

func (h *Handler) serveYouTubePage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(youtubeHTML))
}

func (h *Handler) youtubeUserKey(r *http.Request) (string, error) {
	if h.cfg != nil && h.cfg.MultiUser {
		u := auth.ExtractWebUser(r)
		if u == nil {
			return "", errors.New("sign in to Atlas to use your private YouTube library")
		}
		return strconv.FormatInt(u.ID, 10), nil
	}
	return "local", nil
}

func (h *Handler) youtubeStore() (*youtube.Store, error) {
	h.ytMu.Lock()
	defer h.ytMu.Unlock()
	if h.ytStore != nil {
		return h.ytStore, nil
	}
	if h.ytErr != nil {
		return nil, h.ytErr
	}
	path := ""
	if h.cfg != nil && h.cfg.LibraryPath != "" {
		path = filepath.Join(filepath.Dir(h.cfg.LibraryPath), "youtube-library.json")
	}
	h.ytStore, h.ytErr = youtube.NewStore(path)
	return h.ytStore, h.ytErr
}

func (h *Handler) handleYouTubeAPI(w http.ResponseWriter, r *http.Request, path string) {
	user, err := h.youtubeUserKey(r)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusUnauthorized)
		return
	}
	store, err := h.youtubeStore()
	if err != nil {
		http.Error(w, `{"error":"YouTube library unavailable"}`, http.StatusInternalServerError)
		return
	}
	profileID := strings.TrimSpace(r.URL.Query().Get("profile"))
	if profileID == "" {
		profileID = "default"
	}
	writeJSON := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	fail := func(code int, e error) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": e.Error()})
	}

	switch {
	case path == "/youtube/profiles" && r.Method == http.MethodGet:
		profiles, e := store.Profiles(user)
		if e != nil { fail(http.StatusInternalServerError, e); return }
		publicProfiles := make([]map[string]any, 0, len(profiles))
		for _, p := range profiles { publicProfiles = append(publicProfiles, map[string]any{"id": p.ID, "name": p.Name, "created_at": p.CreatedAt}) }
		writeJSON(publicProfiles)
	case path == "/youtube/profiles" && r.Method == http.MethodPost:
		var body struct { Name string `json:"name"` }
		if json.NewDecoder(r.Body).Decode(&body) != nil { fail(http.StatusBadRequest, youtube.ErrInvalid); return }
		p, e := store.CreateProfile(user, body.Name)
		if e != nil { fail(http.StatusBadRequest, e); return }
		writeJSON(p)
	case strings.HasPrefix(path, "/youtube/profiles/") && r.Method == http.MethodDelete:
		e := store.DeleteProfile(user, strings.TrimPrefix(path, "/youtube/profiles/"))
		if e != nil { fail(http.StatusNotFound, e); return }
		writeJSON(map[string]string{"status":"ok"})
	case path == "/youtube/search" && r.Method == http.MethodGet:
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if q == "" || len(q) > 160 { writeJSON([]youtube.Video{}); return }
		ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
		defer cancel()
		results := providers.SearchYouTubeInnertube(ctx, q)
		videos := make([]youtube.Video, 0, len(results))
		for _, v := range results {
			if v.VideoID == "" { continue }
			videos = append(videos, youtube.Video{ID:v.VideoID, Title:v.Title, Channel:v.Channel, ChannelID:v.ChannelID, Thumbnail:"https://i.ytimg.com/vi/"+url.PathEscape(v.VideoID)+"/hqdefault.jpg", Duration:v.Duration})
		}
		writeJSON(videos)
	case path == "/youtube/library" && r.Method == http.MethodGet:
		p, e := store.Profile(user, profileID)
		if e != nil { fail(http.StatusNotFound, e); return }
		kind := r.URL.Query().Get("kind")
		switch kind {
		case "history": writeJSON(p.History)
		case "watch-later": writeJSON(p.WatchLater)
		case "subscriptions": writeJSON(p.Subscriptions)
		case "home", "recommendations":
			videos := h.fetchYouTubeFeed(r.Context(), p.Subscriptions)
			if kind == "recommendations" { videos = rankLocalRecommendations(videos, p.History) }
			writeJSON(videos)
		default: fail(http.StatusBadRequest, youtube.ErrInvalid)
		}
	case path == "/youtube/subscriptions" && r.Method == http.MethodPost:
		var body struct { ProfileID string `json:"profile_id"`; ChannelID string `json:"channel_id"`; ChannelName string `json:"channel_name"` }
		if json.NewDecoder(r.Body).Decode(&body) != nil { fail(http.StatusBadRequest, youtube.ErrInvalid); return }
		pid := body.ProfileID; if pid == "" { pid = profileID }
		if !validChannelID(body.ChannelID) { fail(http.StatusBadRequest, fmt.Errorf("enter a YouTube channel ID beginning with UC")); return }
		if e := store.Follow(user, pid, body.ChannelID, body.ChannelName); e != nil { fail(http.StatusBadRequest, e); return }
		writeJSON(map[string]string{"status":"ok"})
	case strings.HasPrefix(path, "/youtube/subscriptions/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(path, "/youtube/subscriptions/")
		if e := store.Unfollow(user, profileID, id); e != nil { fail(http.StatusNotFound, e); return }
		writeJSON(map[string]string{"status":"ok"})
	case path == "/youtube/history" && r.Method == http.MethodPost:
		var body struct { ProfileID string `json:"profile_id"`; Video youtube.Video `json:"video"` }
		if json.NewDecoder(r.Body).Decode(&body) != nil { fail(http.StatusBadRequest, youtube.ErrInvalid); return }
		pid := body.ProfileID; if pid == "" { pid = profileID }
		if e := store.RecordWatch(user, pid, body.Video); e != nil { fail(http.StatusBadRequest, e); return }
		writeJSON(map[string]string{"status":"ok"})
	case path == "/youtube/watch-later" && r.Method == http.MethodPost:
		var body struct { ProfileID string `json:"profile_id"`; Video youtube.Video `json:"video"` }
		if json.NewDecoder(r.Body).Decode(&body) != nil { fail(http.StatusBadRequest, youtube.ErrInvalid); return }
		pid := body.ProfileID; if pid == "" { pid = profileID }
		if e := store.AddWatchLater(user, pid, body.Video); e != nil { fail(http.StatusBadRequest, e); return }
		writeJSON(map[string]string{"status":"ok"})
	case strings.HasPrefix(path, "/youtube/watch-later/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(path, "/youtube/watch-later/")
		if e := store.RemoveWatchLater(user, profileID, id); e != nil { fail(http.StatusNotFound, e); return }
		writeJSON(map[string]string{"status":"ok"})
	default:
		fail(http.StatusNotFound, fmt.Errorf("endpoint not found"))
	}
}

func validChannelID(id string) bool {
	id = strings.TrimSpace(id)
	if len(id) != 24 || !strings.HasPrefix(id, "UC") { return false }
	for _, r := range id { if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') { return false } }
	return true
}

func (h *Handler) fetchYouTubeFeed(ctx context.Context, channels []youtube.Channel) []youtube.Video {
	if len(channels) > 20 { channels = channels[:20] }
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 8*time.Second}
	type result struct { videos []youtube.Video }
	ch := make(chan result, len(channels))
	for _, channel := range channels {
		c := channel
		go func() {
			feedURL := "https://www.youtube.com/feeds/videos.xml?channel_id="+url.QueryEscape(c.ID)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
			if err != nil { ch <- result{}; return }
			req.Header.Set("User-Agent", "AtlasServer/YouTubeCatalog (+https://github.com/Deniz-1114/atlas-server)")
			resp, err := client.Do(req)
			if err != nil { ch <- result{}; return }
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK { ch <- result{}; return }
			var feed ytFeed
			if xml.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&feed) != nil { ch <- result{}; return }
			videos := make([]youtube.Video, 0, len(feed.Entries))
			for _, item := range feed.Entries {
				if item.VideoID == "" { continue }
				name := strings.TrimSpace(item.Author.Name); if name == "" { name = c.Name }
				videos = append(videos, youtube.Video{ID:item.VideoID, Title:strings.TrimSpace(item.Title), Channel:name, ChannelID:c.ID, Thumbnail:"https://i.ytimg.com/vi/"+url.PathEscape(item.VideoID)+"/hqdefault.jpg", PublishedAt:item.Published})
			}
			ch <- result{videos:videos}
		}()
	}
	all := make([]youtube.Video, 0, len(channels)*15)
	for range channels { select { case r := <-ch: all = append(all, r.videos...); case <-ctx.Done(): return all } }
	sort.Slice(all, func(i,j int) bool { return all[i].PublishedAt.After(all[j].PublishedAt) })
	if len(all) > 100 { all = all[:100] }
	return all
}

func rankLocalRecommendations(videos, history []youtube.Video) []youtube.Video {
	scores := make(map[string]int)
	for _, v := range history { if v.ChannelID != "" { scores[v.ChannelID] += 2 } else if v.Channel != "" { scores[strings.ToLower(v.Channel)]++ } }
	watched := make(map[string]bool)
	for _, v := range history { watched[v.ID] = true }
	filtered := videos[:0]
	for _, v := range videos { if !watched[v.ID] { filtered = append(filtered, v) } }
	sort.SliceStable(filtered, func(i,j int) bool {
		a,b := filtered[i],filtered[j]
		as,bs := scores[a.ChannelID],scores[b.ChannelID]
		if as==0 { as=scores[strings.ToLower(a.Channel)] }; if bs==0 { bs=scores[strings.ToLower(b.Channel)] }
		if as!=bs { return as>bs }; return a.PublishedAt.After(b.PublishedAt)
	})
	return filtered
}
