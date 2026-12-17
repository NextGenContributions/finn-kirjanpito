package reports

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
	"time"
)

// Year archive format constants. Readers accept every version up to
// YearArchiveFormatVersion, so older archives stay verifiable after upgrades.
const (
	YearArchiveFormat        = "finn-kirjanpito-year-archive"
	YearArchiveFormatVersion = 1

	archiveManifestName = "manifest.json"
	archiveSumsName     = "SHA256SUMS"
	archiveReadmeName   = "README.txt"
	archiveChecksumAlgo = "sha256(SHA256SUMS)"

	maxArchiveEntries        = 20_000
	maxArchiveDirectoryRead  = 8 << 20
	maxArchiveControlBytes   = 16 << 20
	maxArchiveMemberBytes    = 256 << 20
	maxArchiveExpandedBytes  = 1 << 30
	maxArchiveExpansionRatio = 250
	maxArchiveCSVRecord      = 1 << 20
)

var errArchiveLimit = errors.New("archive exceeds verification limits")

// archiveVolatileFields differ between otherwise identical archives and are
// not covered by archive_checksum.
var archiveVolatileFields = []string{"generated_at"}

// YearArchiveManifest is manifest.json. ArchiveChecksum is the SHA-256 of the
// exact SHA256SUMS bytes. SHA256SUMS lists every member except itself and
// manifest.json, so the checksum does not depend on generated_at.
type YearArchiveManifest struct {
	Format            string                      `json:"format"`
	FormatVersion     int                         `json:"format_version"`
	GeneratedAt       time.Time                   `json:"generated_at"`
	VolatileFields    []string                    `json:"volatile_fields"`
	MoneyUnit         string                      `json:"money_unit"`
	Company           booksCompany                `json:"company"`
	FinancialYear     YearArchivePeriod           `json:"financial_year"`
	Retention         YearArchiveRetention        `json:"retention"`
	Files             []YearArchiveFile           `json:"files"`
	Counts            map[string]YearArchiveCount `json:"counts"`
	Warnings          []string                    `json:"warnings"`
	ChecksumAlgorithm string                      `json:"checksum_algorithm"`
	ArchiveChecksum   string                      `json:"archive_checksum"`
}

// YearArchivePeriod identifies the archived financial year.
type YearArchivePeriod struct {
	Year      int    `json:"fy_year"`
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
}

// YearArchiveRetention repeats the KPL 2:10 minimum retention dates.
type YearArchiveRetention struct {
	VouchersUntil   string `json:"vouchers_until"`
	StatementsUntil string `json:"statements_until"`
	Rule            string `json:"rule"`
}

// YearArchiveFile is one member covered by SHA256SUMS. Rows is the number of
// CSV data records (excluding the header) and is omitted for other files.
type YearArchiveFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Rows   *int64 `json:"rows,omitempty"`
}

// YearArchiveCount is a record count. File names the CSV whose data rows
// must equal Count; Dir names a member prefix whose file count must equal it.
type YearArchiveCount struct {
	Count int64  `json:"count"`
	File  string `json:"file,omitempty"`
	Dir   string `json:"dir,omitempty"`
}

// Archive problem kinds reported by VerifyYearArchive.
const (
	ArchiveProblemUnreadable  = "unreadable"
	ArchiveProblemManifest    = "manifest_invalid"
	ArchiveProblemVersion     = "unsupported_version"
	ArchiveProblemMissing     = "missing"
	ArchiveProblemModified    = "modified"
	ArchiveProblemUnexpected  = "unexpected"
	ArchiveProblemDuplicate   = "duplicate"
	ArchiveProblemCount       = "count_mismatch"
	ArchiveProblemSums        = "sums_mismatch"
	ArchiveProblemChecksum    = "checksum_mismatch"
	ArchiveProblemStoredSum   = "stored_checksum_mismatch"
	ArchiveProblemStoredBytes = "stored_file_changed"
)

// ArchiveProblem is one verification finding.
type ArchiveProblem struct {
	Kind   string `json:"kind"`
	Path   string `json:"path,omitempty"`
	Detail string `json:"detail"`
}

// ArchiveReport is the result of verifying an archive.
type ArchiveReport struct {
	Format          string                      `json:"format"`
	FormatVersion   int                         `json:"format_version"`
	Company         booksCompany                `json:"company"`
	FinancialYear   YearArchivePeriod           `json:"financial_year"`
	GeneratedAt     time.Time                   `json:"generated_at"`
	ArchiveChecksum string                      `json:"archive_checksum"`
	FilesChecked    int                         `json:"files_checked"`
	Counts          map[string]YearArchiveCount `json:"counts"`
	Warnings        []string                    `json:"warnings"`
	Problems        []ArchiveProblem            `json:"problems"`
}

// OK reports whether the archive verified without problems.
func (r ArchiveReport) OK() bool { return len(r.Problems) == 0 }

func (r *ArchiveReport) add(kind, path, format string, args ...any) {
	r.Problems = append(r.Problems, ArchiveProblem{Kind: kind, Path: path, Detail: fmt.Sprintf(format, args...)})
}

// String renders a plain-text report for the command line.
func (r ArchiveReport) String() string {
	var b strings.Builder
	if r.FormatVersion > 0 {
		fmt.Fprintf(&b, "Archive: %s v%d, %s (%s), financial year %d (%s – %s)\n", r.Format, r.FormatVersion,
			r.Company.Name, r.Company.Business, r.FinancialYear.Year, r.FinancialYear.StartDate, r.FinancialYear.EndDate)
		fmt.Fprintf(&b, "Archive checksum: %s\nFiles checked: %d\n", r.ArchiveChecksum, r.FilesChecked)
	}
	for _, w := range r.Warnings {
		fmt.Fprintf(&b, "Warning (recorded at creation): %s\n", w)
	}
	if r.OK() {
		b.WriteString("Result: OK — every file matches the manifest and SHA256SUMS.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Result: FAILED — %d problem(s):\n", len(r.Problems))
	for _, p := range r.Problems {
		if p.Path != "" {
			fmt.Fprintf(&b, "  [%s] %s: %s\n", p.Kind, p.Path, p.Detail)
		} else {
			fmt.Fprintf(&b, "  [%s] %s\n", p.Kind, p.Detail)
		}
	}
	return b.String()
}

// VerifyYearArchiveFile verifies an archive ZIP on disk.
func VerifyYearArchiveFile(path string) (ArchiveReport, error) {
	f, err := os.Open(path) //nolint:gosec // The operator chooses which archive to verify.
	if err != nil {
		return ArchiveReport{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ArchiveReport{}, err
	}
	return VerifyYearArchive(f, info.Size()), nil
}

// VerifyYearArchive checks every member against manifest.json and SHA256SUMS:
// missing, changed, unexpected and duplicate members, CSV row counts, record
// counts and the top-level archive checksum. It reports problems instead of
// failing so a damaged archive still yields a readable report.
func VerifyYearArchive(r io.ReaderAt, size int64) ArchiveReport {
	var report ArchiveReport
	directory := &archiveDirectoryReader{ReaderAt: r, remaining: maxArchiveDirectoryRead, bounded: true}
	z, err := zip.NewReader(directory, size)
	if err != nil {
		report.add(ArchiveProblemUnreadable, "", "not a readable ZIP file: %v", err)
		return report
	}
	directory.bounded = false
	if len(z.File) > maxArchiveEntries {
		report.add(ArchiveProblemUnreadable, "", "%v: more than %d ZIP entries", errArchiveLimit, maxArchiveEntries)
		return report
	}
	members := make(map[string]*zip.File, len(z.File))
	var expanded uint64
	for _, f := range z.File {
		limit := archiveMemberLimit(f)
		if f.UncompressedSize64 > uint64(limit) || f.UncompressedSize64 > maxArchiveExpandedBytes-expanded {
			report.add(ArchiveProblemUnreadable, f.Name, "%v: expanded size or compression ratio too large", errArchiveLimit)
			return report
		}
		expanded += f.UncompressedSize64
		if _, dup := members[f.Name]; dup {
			report.add(ArchiveProblemDuplicate, f.Name, "member appears more than once")
			continue
		}
		members[f.Name] = f
	}
	manifestFile := members[archiveManifestName]
	if manifestFile == nil {
		report.add(ArchiveProblemMissing, archiveManifestName, "manifest is missing; the archive cannot be verified")
		return report
	}
	remaining := int64(maxArchiveExpandedBytes)
	raw, err := readArchiveMember(manifestFile, &remaining)
	if err != nil {
		report.add(ArchiveProblemManifest, archiveManifestName, "cannot read manifest: %v", err)
		return report
	}
	var m YearArchiveManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		report.add(ArchiveProblemManifest, archiveManifestName, "manifest is not valid JSON: %v", err)
		return report
	}
	report.Format, report.FormatVersion, report.Company = m.Format, m.FormatVersion, m.Company
	report.FinancialYear, report.GeneratedAt, report.ArchiveChecksum = m.FinancialYear, m.GeneratedAt, m.ArchiveChecksum
	report.Counts, report.Warnings = m.Counts, m.Warnings
	if m.Format != YearArchiveFormat {
		report.add(ArchiveProblemManifest, archiveManifestName, "format %q is not %q", m.Format, YearArchiveFormat)
		return report
	}
	if m.FormatVersion < 1 || m.FormatVersion > YearArchiveFormatVersion {
		report.add(ArchiveProblemVersion, archiveManifestName,
			"format version %d is not supported by this verifier (supports 1–%d); use a newer version or verify SHA256SUMS by hand",
			m.FormatVersion, YearArchiveFormatVersion)
		return report
	}
	if len(m.Files) > maxArchiveEntries || len(m.Counts) > maxArchiveEntries {
		report.add(ArchiveProblemUnreadable, archiveManifestName, "%v: too many manifest entries", errArchiveLimit)
		return report
	}

	listed := make(map[string]YearArchiveFile, len(m.Files))
	for _, f := range m.Files {
		if _, dup := listed[f.Path]; dup || f.Path == archiveManifestName || f.Path == archiveSumsName {
			report.add(ArchiveProblemManifest, f.Path, "listed twice or lists a control file")
			continue
		}
		listed[f.Path] = f
		report.FilesChecked++
		member := members[f.Path]
		if member == nil {
			report.add(ArchiveProblemMissing, f.Path, "listed in the manifest but not in the archive")
			continue
		}
		hash, n, rows, err := hashArchiveMember(member, f.Rows != nil, &remaining)
		switch {
		case errors.Is(err, errArchiveLimit):
			report.add(ArchiveProblemUnreadable, f.Path, "cannot read member: %v", err)
		case err != nil:
			report.add(ArchiveProblemModified, f.Path, "cannot read member: %v", err)
		case hash != f.SHA256 || n != f.Size:
			report.add(ArchiveProblemModified, f.Path, "SHA-256 %s (%d bytes) differs from manifest %s (%d bytes)", hash, n, f.SHA256, f.Size)
		case f.Rows != nil && rows != *f.Rows:
			report.add(ArchiveProblemCount, f.Path, "%d data rows, manifest says %d", rows, *f.Rows)
		}
	}
	names := make([]string, 0, len(members))
	for name := range members {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if _, ok := listed[name]; !ok && name != archiveManifestName && name != archiveSumsName {
			report.add(ArchiveProblemUnexpected, name, "member is not listed in the manifest")
		}
	}
	verifyArchiveSums(&report, members[archiveSumsName], m, &remaining)
	verifyArchiveCounts(&report, m, listed)
	return report
}

func verifyArchiveSums(report *ArchiveReport, sums *zip.File, m YearArchiveManifest, remaining *int64) {
	if sums == nil {
		report.add(ArchiveProblemMissing, archiveSumsName, "checksum list is missing")
		return
	}
	raw, err := readArchiveMember(sums, remaining)
	if err != nil {
		report.add(ArchiveProblemSums, archiveSumsName, "cannot read checksum list: %v", err)
		return
	}
	if got := sha256Hex(raw); got != m.ArchiveChecksum {
		report.add(ArchiveProblemChecksum, archiveSumsName, "SHA-256 of SHA256SUMS is %s, manifest archive_checksum is %s", got, m.ArchiveChecksum)
	}
	if !bytes.Equal(raw, archiveSumsBytes(m.Files)) {
		report.add(ArchiveProblemSums, archiveSumsName, "checksum list does not match the manifest file list")
	}
}

func verifyArchiveCounts(report *ArchiveReport, m YearArchiveManifest, listed map[string]YearArchiveFile) {
	keys := make([]string, 0, len(m.Counts))
	for k := range m.Counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	paths := make([]string, 0, len(listed))
	for path := range listed {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, k := range keys {
		c := m.Counts[k]
		switch {
		case c.File != "":
			f, ok := listed[c.File]
			if !ok || f.Rows == nil {
				report.add(ArchiveProblemCount, c.File, "count %q refers to a file without a row count", k)
			} else if *f.Rows != c.Count {
				report.add(ArchiveProblemCount, c.File, "count %q is %d but the file lists %d rows", k, c.Count, *f.Rows)
			}
		case c.Dir != "":
			start := sort.SearchStrings(paths, c.Dir)
			n := int64(sort.Search(len(paths)-start, func(i int) bool {
				return !strings.HasPrefix(paths[start+i], c.Dir)
			}))
			if n != c.Count {
				report.add(ArchiveProblemCount, c.Dir, "count %q is %d but the manifest lists %d files there", k, c.Count, n)
			}
		}
	}
}

// archiveSumsBytes renders the sha256sum(1)-compatible checksum list in
// manifest order ("<hash>  <path>\n").
func archiveSumsBytes(list []YearArchiveFile) []byte {
	var b bytes.Buffer
	for _, f := range list {
		fmt.Fprintf(&b, "%s  %s\n", f.SHA256, f.Path)
	}
	return b.Bytes()
}

// Restrict directory parsing before archive/zip has counted the entries.
type archiveDirectoryReader struct {
	io.ReaderAt
	remaining int
	bounded   bool
}

func (r *archiveDirectoryReader) ReadAt(p []byte, off int64) (int, error) {
	if r.bounded {
		if len(p) > r.remaining {
			return 0, fmt.Errorf("%w: ZIP directory too large", errArchiveLimit)
		}
		r.remaining -= len(p)
	}
	return r.ReaderAt.ReadAt(p, off)
}

func archiveMemberLimit(f *zip.File) int64 {
	limit := int64(maxArchiveMemberBytes)
	if f.Name == archiveManifestName || f.Name == archiveSumsName {
		limit = maxArchiveControlBytes
	}
	if f.CompressedSize64 <= math.MaxInt64/maxArchiveExpansionRatio {
		limit = min(limit, int64(f.CompressedSize64)*maxArchiveExpansionRatio)
	}
	return limit
}

// Account for actual decompression, including bytes read before an error.
func readBoundedArchiveMember(f *zip.File, remaining *int64, read func(io.Reader) error) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	limit := min(archiveMemberLimit(f), max(*remaining, 0))
	r := &io.LimitedReader{R: rc, N: limit + 1}
	err = read(r)
	*remaining -= limit + 1 - r.N
	if r.N == 0 {
		return fmt.Errorf("%w: expanded size or compression ratio too large", errArchiveLimit)
	}
	return err
}

func readArchiveMember(f *zip.File, remaining *int64) ([]byte, error) {
	var data []byte
	err := readBoundedArchiveMember(f, remaining, func(r io.Reader) error {
		var err error
		data, err = io.ReadAll(r)
		return err
	})
	return data, err
}

// hashArchiveMember hashes a member and, for CSVs, counts data records.
func hashArchiveMember(f *zip.File, countRows bool, remaining *int64) (string, int64, int64, error) {
	h := sha256.New()
	counter := &byteCounter{}
	var rows int64 = -1
	err := readBoundedArchiveMember(f, remaining, func(r io.Reader) error {
		tee := io.TeeReader(r, io.MultiWriter(h, counter))
		if !countRows {
			_, err := io.Copy(io.Discard, tee)
			return err
		}
		bounded := &csvRecordReader{LimitedReader: io.LimitedReader{R: tee, N: maxArchiveCSVRecord}}
		reader := csv.NewReader(bounded)
		reader.FieldsPerRecord = -1
		reader.ReuseRecord = true
		var offset int64
		for {
			_, readErr := reader.Read()
			if errors.Is(readErr, io.EOF) {
				rows = max(rows, 0)
				return nil
			}
			if readErr != nil {
				return fmt.Errorf("invalid CSV: %w", readErr)
			}
			// Refill only bytes the CSV parser consumed, not its read-ahead.
			bounded.N += reader.InputOffset() - offset
			offset = reader.InputOffset()
			rows++
		}
	})
	if err != nil {
		return "", 0, 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), counter.n, rows, nil
}

type csvRecordReader struct{ io.LimitedReader }

func (r *csvRecordReader) Read(p []byte) (int, error) {
	if r.N <= 0 {
		return 0, fmt.Errorf("%w: CSV record too large", errArchiveLimit)
	}
	return r.LimitedReader.Read(p)
}

type byteCounter struct{ n int64 }

func (c *byteCounter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
