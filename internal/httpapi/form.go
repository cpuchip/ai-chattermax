package httpapi

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
)

// maxFormText is all an upload form may hold besides the contents of its files:
// field names, file names, text fields. The upload uses no text field.
const maxFormText = 64 * 1024

var (
	errFormText     = errors.New("too much text in the upload form")
	errFormFileSize = errors.New("a file in the upload is too large")
	errFormFiles    = errors.New("too many files in the upload")
	errFormDisk     = errors.New("could not keep the upload on disk")
)

type formFile struct {
	name string
	path string
	size int64
}

// formReader lets file contents through and counts everything else.
type formReader struct {
	r      io.Reader
	inFile bool
	text   int
}

func (f *formReader) Read(p []byte) (int, error) {
	if !f.inFile {
		if f.text >= maxFormText {
			return 0, errFormText
		}
		p = p[:min(len(p), maxFormText-f.text)]
	}
	n, err := f.r.Read(p)
	if !f.inFile {
		f.text += n
	}
	return n, err
}

// readUploadForm copies the files of an upload to temp and keeps nothing else.
// ParseMultipartForm would hold up to 10 MB of text fields per request in
// memory, for as long as the upload waits. After an error nothing is left in
// temp; without one the caller removes it.
func readUploadForm(r *http.Request, temp *uploadTemp, maxFile int64, maxFiles int) (files []formFile, err error) {
	body := &formReader{r: r.Body}
	r.Body = struct {
		io.Reader
		io.Closer
	}{body, r.Body}
	defer func() {
		// Read a refused upload to its end, as before (the caller has capped the
		// body): a browser may drop an answer that comes while it is still sending.
		if err != nil {
			temp.remove()
			_, _ = io.Copy(io.Discard, body.r)
		}
	}()
	form, err := r.MultipartReader()
	if err != nil {
		return nil, err
	}
	temp.dir, err = os.MkdirTemp("", uploadDirPrefix)
	if err != nil {
		return nil, errors.Join(errFormDisk, err)
	}
	for {
		part, err := form.NextPart()
		if err == io.EOF {
			return files, nil
		}
		if err != nil {
			return nil, err
		}
		if n := part.FormName(); part.FileName() == "" || n != "files" && n != "file" {
			if _, err := io.Copy(io.Discard, part); err != nil {
				return nil, err
			}
			continue
		}
		if len(files) == maxFiles {
			return nil, errFormFiles
		}
		f := formFile{name: part.FileName(), path: filepath.Join(temp.dir, strconv.Itoa(len(files)))}
		body.inFile = true
		f.size, err = saveFormFile(temp, f.path, part, maxFile)
		body.inFile = false
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
}

func saveFormFile(temp *uploadTemp, path string, from io.Reader, maxFile int64) (int64, error) {
	out, err := temp.create(path)
	if err != nil {
		return 0, errors.Join(errFormDisk, err)
	}
	src := &readError{r: io.LimitReader(from, maxFile+1)}
	n, err := io.Copy(out, src)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	switch {
	case errors.Is(err, errFormSpace):
		return 0, err
	case src.err != nil:
		return 0, src.err // the sender's side
	case err != nil:
		return 0, errors.Join(errFormDisk, err)
	case n > maxFile:
		return 0, errFormFileSize
	}
	return n, nil
}

// readError remembers whether a copy failed on the reading side.
type readError struct {
	r   io.Reader
	err error
}

func (e *readError) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil && err != io.EOF {
		e.err = err
	}
	return n, err
}
