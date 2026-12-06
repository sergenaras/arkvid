package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"arkvid/internal/archive"
	"arkvid/internal/config"
	"arkvid/internal/db"
	"arkvid/internal/doctor"
	"arkvid/internal/queue"
	"arkvid/internal/server"
	"arkvid/internal/source"
	"arkvid/internal/source/youtube"
	"arkvid/internal/transcribe"
	"arkvid/internal/tray"
	"arkvid/internal/updater"
)

var version = config.Version

func main() {
	tray.AttachConsoleIfCLI()
	prependBundledToolsToPath()
	updater.CleanupOldBinary()

	if len(os.Args) < 2 {
		// On Windows, double-clicking arkvid.exe launches the Web UI & system tray directly.
		if tray.Supported() {
			if err := cmdServe([]string{"--open"}); err != nil {
				os.Exit(1)
			}
			return
		}
		printUsage()
		os.Exit(1)
	}

	cmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch cmd {
	case "serve":
		err = cmdServe(args)
	case "add":
		err = cmdAdd(args)
	case "search":
		err = cmdSearch(args)
	case "verify":
		err = cmdVerify(args)
	case "reindex":
		err = cmdReindex(args)
	case "doctor":
		err = cmdDoctor(args)
	case "update":
		err = cmdUpdate(args)
	case "version", "-v", "--version":
		fmt.Printf("arkvid %s\n", version)
		return
	case "help", "-h", "--help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "Bilinmeyen komut: %s\n\n", cmd)
		printUsage()
		os.Exit(1)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "Hata: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Print(`arkvid — Çevrimdışı Video Arşivleme ve Bilgi Koruma Sistemi

Kullanım:
  arkvid <komut> [seçenekler]

Komutlar:
  serve    Yerel çevrimdışı web arayüzünü ve arka plan indirme kuyruğunu başlatır
  add      Tekil video, oynatma listesi veya kanal indirir
  search   Başlık, açıklama ve altyazılar içinde çevrimdışı tam metin arama yapar
  verify   Arşivdeki tüm dosyaların SHA-256 bütünlüğünü doğrular
  reindex  Diskteki dosyalardan (info.json, *.vtt, SHA256SUMS) veritabanını sıfırdan kurar
  doctor   yt-dlp, ffmpeg ve JS çalışma zamanı (deno/node) bağımlılıklarını denetler
  update   GitHub Releases üzerinden SHA-256 doğrulamalı yeni sürüm kontrolü ve güncelleme
  version  Sürüm bilgisini gösterir

Örnekler:
  arkvid doctor
  arkvid add --dir ./archive "https://www.youtube.com/watch?v=..."
  arkvid serve --dir ./archive --addr 127.0.0.1:8080
  arkvid search --dir ./archive "su arıtma"
  arkvid verify --dir ./archive
`)
}

func setupRuntime(cfg config.Config) (*db.Store, *archive.Manager, *queue.Manager, error) {
	if err := cfg.EnsureDirs(); err != nil {
		return nil, nil, nil, err
	}
	store, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, nil, nil, err
	}
	archiver := archive.NewManager(cfg, store)
	reg := source.NewRegistry(youtube.New(cfg))
	qm := queue.NewManager(cfg, store, archiver, reg)
	return store, archiver, qm, nil
}

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	cfg := config.Default()
	fs.StringVar(&cfg.YTDLPPath, "yt-dlp", cfg.YTDLPPath, "yt-dlp yolu")
	fs.StringVar(&cfg.FFmpegPath, "ffmpeg", cfg.FFmpegPath, "ffmpeg yolu")
	_ = fs.Parse(args)

	rep := doctor.Run(context.Background(), cfg.YTDLPPath, cfg.FFmpegPath, cfg.FFprobePath)
	fmt.Println("arkvid Ortam Denetimi")
	fmt.Println(strings.Repeat("─", 56))
	for _, c := range rep.Checks {
		icon := "✓"
		switch c.Status {
		case doctor.StatusWarn:
			icon = "!"
		case doctor.StatusMissing:
			icon = "✗"
		}
		ver := c.Version
		if ver == "" {
			ver = "-"
		}
		fmt.Printf("[%s] %-8s  %-18s  %s\n", icon, c.Name, ver, c.Message)
		if c.Suggestion != "" && c.Status != doctor.StatusOK {
			fmt.Printf("    Öneri: %s\n", c.Suggestion)
		}
	}
	fmt.Println(strings.Repeat("─", 56))
	if rep.JSRuntime != "" {
		fmt.Printf("Seçilen JS çalışma zamanı: %s\n", rep.JSRuntime)
	}
	if rep.Ready {
		fmt.Println("Durum: HAZIR")
	} else {
		fmt.Println("Durum: EKSİK ZORUNLU BAĞIMLILIKLAR VAR")
	}
	return nil
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	cfg := config.Default()
	// On Windows GUI launch, default archive/models/config folders next to arkvid.exe
	// so double-clicking from a shortcut or Explorer always finds the portable vault.
	if tray.Supported() {
		if exeDir := executableDir(); exeDir != "" {
			if os.Getenv("ARKVID_DIR") == "" {
				cfg.ArchiveDir = filepath.Join(exeDir, "archive")
			}
			if os.Getenv("ARKVID_MODELS_DIR") == "" {
				cfg.ModelsDir = filepath.Join(exeDir, "models")
			}
			if os.Getenv("ARKVID_COOKIES_FILE") == "" {
				cfg.CookiesFile = filepath.Join(exeDir, "config", "cookies.txt")
			}
		}
	}
	var openBrowser bool
	fs.StringVar(&cfg.ArchiveDir, "dir", cfg.ArchiveDir, "Arşiv kök dizini")
	fs.StringVar(&cfg.ListenAddr, "addr", cfg.ListenAddr, "Dinlenecek HTTP adresi")
	fs.IntVar(&cfg.MaxHeight, "max-height", cfg.MaxHeight, "Maksimum video yüksekliği (örn. 1080, 720)")
	fs.StringVar(&cfg.CookiesFromBrowser, "cookies", cfg.CookiesFromBrowser, "Tarayıcı çerezleri (chrome, firefox, safari)")
	fs.IntVar(&cfg.SleepSeconds, "sleep", cfg.SleepSeconds, "İstekler arası bekleme (saniye)")
	fs.BoolVar(&cfg.TranscodeFallback, "transcode-fallback", cfg.TranscodeFallback, "H.264 yoksa ffmpeg ile H.264 MP4'e dönüştür")
	fs.BoolVar(&openBrowser, "open", false, "Başlatıldığında tarayıcıda web arayüzünü otomatik aç")
	_ = fs.Parse(args)

	webURL := browserURL(cfg.ListenAddr)

	// Single-instance check: if arkvid is already running on this address, just open the browser.
	if openBrowser && isServerAlive(webURL) {
		tray.OpenURL(webURL)
		return nil
	}

	store, archiver, qm, err := setupRuntime(cfg)
	if err != nil {
		return err
	}
	defer store.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	qm.Start(ctx)
	tm := transcribe.NewManager(cfg, store, archiver)
	tm.Start(ctx)

	var restartRequested atomic.Bool
	srv := server.New(cfg, store, archiver, qm, tm)
	srv.SetRestartHandler(func() {
		restartRequested.Store(true)
		stop()
	})
	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv,
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	absDir, _ := cfg.AbsArchiveDir()
	fmt.Printf("arkvid %s çalışıyor\n", version)
	fmt.Printf("  Web Arayüzü : %s\n", webURL)
	fmt.Printf("  Arşiv Dizini: %s\n", absDir)
	fmt.Println("Durdurmak için Ctrl+C tuşlayın.")

	srvErrCh := make(chan error, 1)
	go func() {
		err := httpSrv.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			srvErrCh <- err
			stop()
			return
		}
		srvErrCh <- nil
	}()

	if openBrowser {
		go func() {
			for i := 0; i < 40; i++ {
				if isServerAlive(webURL) {
					tray.OpenURL(webURL)
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
		}()
	}

	if tray.Supported() {
		tray.Run(ctx, tray.Options{
			Tooltip:    fmt.Sprintf("arkvid v%s — Çevrimdışı Video Arşivi", version),
			WebURL:     webURL,
			ArchiveDir: absDir,
			OnQuit:     stop,
		})
	}

	srvErr := <-srvErrCh
	if srvErr != nil {
		return srvErr
	}
	if restartRequested.Load() {
		_ = store.Close()
		fmt.Println("Yeni sürüm ile yeniden başlatılıyor...")
		return updater.RestartSelf()
	}
	return nil
}

func browserURL(listenAddr string) string {
	addr := strings.TrimSpace(listenAddr)
	if strings.HasPrefix(addr, ":") {
		return "http://127.0.0.1" + addr
	}
	if strings.HasPrefix(addr, "0.0.0.0:") {
		return "http://127.0.0.1:" + strings.TrimPrefix(addr, "0.0.0.0:")
	}
	return "http://" + addr
}

func isServerAlive(webURL string) bool {
	c := &http.Client{Timeout: 400 * time.Millisecond}
	resp, err := c.Get(webURL + "/api/version")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func executableDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return filepath.Dir(exe)
}

func cmdUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	var checkOnly bool
	fs.BoolVar(&checkOnly, "check", false, "Yalnızca yeni sürüm olup olmadığını kontrol et")
	_ = fs.Parse(args)

	u := updater.New()
	ctx := context.Background()
	if checkOnly {
		res, err := u.Check(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("Depo         : %s\n", res.Repo)
		fmt.Printf("Mevcut Sürüm : v%s\n", res.CurrentVersion)
		fmt.Printf("Son Sürüm    : v%s\n", res.LatestVersion)
		fmt.Printf("Durum        : %s\n", res.Message)
		if res.ReleaseURL != "" {
			fmt.Printf("Bağlantı     : %s\n", res.ReleaseURL)
		}
		return nil
	}

	fmt.Println("GitHub Releases üzerinden güncelleme kontrol ediliyor...")
	res, err := u.Apply(ctx)
	if err != nil {
		return err
	}
	fmt.Println(res.Message)
	if res.Updated {
		fmt.Printf("SHA-256: %s\n", res.SHA256)
		fmt.Println("Not: Sunucu arka planda çalışıyorsa `./run restart` ile yeni sürüme geçebilirsiniz.")
	}
	return nil
}

func cmdAdd(args []string) error {
	fs := flag.NewFlagSet("add", flag.ExitOnError)
	cfg := config.Default()
	fs.StringVar(&cfg.ArchiveDir, "dir", cfg.ArchiveDir, "Arşiv kök dizini")
	fs.IntVar(&cfg.MaxHeight, "max-height", cfg.MaxHeight, "Maksimum video yüksekliği (örn. 1080, 720)")
	fs.StringVar(&cfg.CookiesFromBrowser, "cookies", cfg.CookiesFromBrowser, "Tarayıcı çerezleri (chrome, firefox, safari)")
	fs.IntVar(&cfg.SleepSeconds, "sleep", cfg.SleepSeconds, "İstekler arası bekleme (saniye)")
	fs.BoolVar(&cfg.TranscodeFallback, "transcode-fallback", cfg.TranscodeFallback, "H.264 yoksa ffmpeg ile H.264 MP4'e dönüştür")
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		return fmt.Errorf("bir YouTube video, oynatma listesi veya kanal URL'si belirtmelisiniz")
	}
	targetURL := fs.Arg(0)

	store, _, qm, err := setupRuntime(cfg)
	if err != nil {
		return err
	}
	defer store.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ch, unsub := qm.Subscribe()
	defer unsub()
	go func() {
		for ev := range ch {
			switch ev.Type {
			case "job_update":
				if ev.Job != nil {
					fmt.Printf("\r[%-14s] %5.1f%% (%d/%d) %s %s",
						ev.Job.Status, ev.Job.ProgressPct, ev.Job.CompletedItems, ev.Job.TotalItems,
						truncate(ev.Job.CurrentItem, 48), ev.Job.Speed)
				}
			case "video_added":
				fmt.Printf("\n✓ Arşivlendi (ID #%d): %s\n", ev.VideoID, ev.Message)
			}
		}
	}()

	tf := cfg.TranscodeFallback
	job, err := qm.RunOneShot(ctx, targetURL, source.DownloadOptions{
		MaxHeight:          cfg.MaxHeight,
		CookiesFromBrowser: cfg.CookiesFromBrowser,
		SleepSeconds:       cfg.SleepSeconds,
		TranscodeFallback:  &tf,
	}, nil)
	fmt.Println()
	if err != nil {
		return err
	}
	fmt.Printf("Tamamlandı: %d/%d video arşivlendi (%s)\n", job.CompletedItems, job.TotalItems, job.Title)
	return nil
}

func cmdSearch(args []string) error {
	fs := flag.NewFlagSet("search", flag.ExitOnError)
	cfg := config.Default()
	var lang string
	var limit int
	fs.StringVar(&cfg.ArchiveDir, "dir", cfg.ArchiveDir, "Arşiv kök dizini")
	fs.StringVar(&lang, "lang", "", "Sadece belirli altyazı dilinde ara (tr, en vb.)")
	fs.IntVar(&limit, "limit", 20, "Maksimum sonuç sayısı")
	_ = fs.Parse(args)

	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		return fmt.Errorf("aranacak metni belirtin: arkvid search \"su arıtma\"")
	}

	store, _, _, err := setupRuntime(cfg)
	if err != nil {
		return err
	}
	defer store.Close()

	hits, err := store.Search(context.Background(), query, lang, limit)
	if err != nil {
		return err
	}
	if len(hits) == 0 {
		fmt.Println("Eşleşen sonuç bulunamadı.")
		return nil
	}
	for _, h := range hits {
		fmt.Printf("\n#%d  %s  [%s | %s]\n", h.Video.ID, h.Video.Title, h.Video.UploaderName, formatDuration(h.Video.DurationSec))
		fmt.Printf("    Klasör: %s\n", h.Video.DirPath)
		for _, cm := range h.CueMatches {
			clean := strings.ReplaceAll(strings.ReplaceAll(cm.Snippet, "<mark>", "["), "</mark>", "]")
			fmt.Printf("    %s (%s): %s\n", formatTimestamp(cm.StartSec), cm.Lang, clean)
		}
	}
	return nil
}

func cmdVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	cfg := config.Default()
	var videoID int64
	fs.StringVar(&cfg.ArchiveDir, "dir", cfg.ArchiveDir, "Arşiv kök dizini")
	fs.Int64Var(&videoID, "video", 0, "Sadece belirli bir video ID'sini doğrula")
	_ = fs.Parse(args)

	store, archiver, _, err := setupRuntime(cfg)
	if err != nil {
		return err
	}
	defer store.Close()

	ctx := context.Background()
	if videoID > 0 {
		rep, err := archiver.VerifyVideo(ctx, videoID)
		if err != nil {
			return err
		}
		fmt.Printf("Video #%d (%s): %s\n", rep.VideoID, rep.Title, strings.ToUpper(rep.Status))
		for _, f := range rep.Files {
			fmt.Printf("  [%-9s] %s\n", f.Status, f.RelPath)
		}
		if rep.Status != "ok" {
			return fmt.Errorf("bütünlük doğrulaması başarısız")
		}
		return nil
	}

	summary, err := archiver.VerifyAll(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("Doğrulanan: %d | Sağlam: %d | Bozuk: %d | Eksik: %d\n",
		summary.CheckedVideos, summary.OKVideos, summary.CorruptedVideos, summary.MissingVideos)
	for _, rep := range summary.Reports {
		if rep.Status != "ok" {
			fmt.Printf("  [!] #%d %s (%s)\n", rep.VideoID, rep.Title, rep.Status)
			for _, f := range rep.Files {
				if f.Status != "ok" {
					fmt.Printf("      - %s: %s\n", f.RelPath, f.Status)
				}
			}
		}
	}
	if summary.CorruptedVideos > 0 || summary.MissingVideos > 0 {
		return fmt.Errorf("arşivde bozuk veya eksik dosyalar tespit edildi")
	}
	return nil
}

func cmdReindex(args []string) error {
	fs := flag.NewFlagSet("reindex", flag.ExitOnError)
	cfg := config.Default()
	fs.StringVar(&cfg.ArchiveDir, "dir", cfg.ArchiveDir, "Arşiv kök dizini")
	_ = fs.Parse(args)

	store, archiver, _, err := setupRuntime(cfg)
	if err != nil {
		return err
	}
	defer store.Close()

	res, err := archiver.Reindex(context.Background())
	if err != nil {
		return err
	}
	fmt.Printf("Yeniden indeksleme tamamlandı: %d video indekslendi.\n", res.IndexedVideos)
	for _, e := range res.Errors {
		fmt.Fprintf(os.Stderr, "  Uyarı: %s\n", e)
	}
	return nil
}

func formatDuration(sec int) string {
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func formatTimestamp(sec float64) string {
	return formatDuration(int(sec))
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

// prependBundledToolsToPath checks for a sibling "tools" directory next to the arkvid
// executable so self-contained native bundles work with zero system/Homebrew dependencies.
func prependBundledToolsToPath() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	toolsDir := filepath.Join(filepath.Dir(exe), "tools")
	if st, err := os.Stat(toolsDir); err == nil && st.IsDir() {
		cur := os.Getenv("PATH")
		if cur == "" {
			_ = os.Setenv("PATH", toolsDir)
		} else if !strings.HasPrefix(cur, toolsDir+string(os.PathListSeparator)) {
			_ = os.Setenv("PATH", toolsDir+string(os.PathListSeparator)+cur)
		}
	}
}
