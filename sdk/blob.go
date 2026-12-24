package sdk

import (
	"context"
	"encoding/base64"
	"fmt"
)

// MaxBlobRead is the most bytes one blob/get returns.
const MaxBlobRead = 8 << 20

// ReadBlob returns the content of the blob with digest, read with blob/get
// in parts of at most MaxBlobRead bytes. Only a blob the Run was given can
// be read: a file or the snapshot of a folder (a tar archive) that the
// object of the Run, or an object it refers to, holds in a field with the
// format up1x-file or up1x-dir, the planRef it was approved with
// (Request.ApprovedPlan), or a blob it wrote itself, such as a blob of its
// plan. Any other digest fails with CodeDenied.
func (r *Request) ReadBlob(ctx context.Context, digest string) ([]byte, error) {
	var out []byte
	for {
		var res blobGetResult
		err := r.conn.Call(ctx, methodBlobGet, blobGetParams{
			RunToken: r.token, Digest: digest, Offset: int64(len(out)), Length: MaxBlobRead,
		}, &res)
		if err != nil {
			return nil, kernelError(err)
		}
		if out == nil {
			out = make([]byte, 0, res.Size)
		}
		out = append(out, res.Data...)
		switch n := int64(len(out)); {
		case n == res.Size:
			return out, nil
		case n > res.Size || len(res.Data) == 0:
			return nil, fmt.Errorf("read blob %s: got %d bytes of %d", digest, n, res.Size)
		}
	}
}

// PlanRef returns the planRef of a Plan with content, what the plugin can
// run exactly as planned. The kernel keeps it sealed and sends its digest
// as Request.ApprovedPlan to the invoke of the Run approved with the plan. That
// invoke registers the secrets in content with Request.Mask again before it
// writes them anywhere, as the kernel may have been restarted since the dry run.
func PlanRef(content []byte) map[string]any {
	return map[string]any{"data": base64.StdEncoding.EncodeToString(content)}
}

// PlanBlob returns an entry of the blobs of a Plan with content. The
// kernel keeps a sensitive one sealed, never shows it, and deletes it when
// the Run ends.
func PlanBlob(content []byte, sensitive bool) map[string]any {
	return map[string]any{"data": base64.StdEncoding.EncodeToString(content), "sensitive": sensitive}
}
