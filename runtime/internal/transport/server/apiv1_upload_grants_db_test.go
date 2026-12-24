package server

import (
	"net/http"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/blobstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1_AnUploadStaysUsableAfterARestart(t *testing.T) {
	x := newV1Harness(t)
	if err := x.d.gdb.AutoMigrate(&models.PublicUploadGrant{}); err != nil {
		t.Fatal(err)
	}
	x.d.blobStore = blobstore.New(t.TempDir())
	_, sk, _ := x.project(t, `{"enabled":true}`)
	server := map[string]string{"Authorization": "Bearer " + sk}
	token := func(user string) map[string]string {
		_, minted := x.do(t, "POST", "/v1/users/"+user+"/token", server, `{}`)
		return map[string]string{"Authorization": "Bearer " + minted["token"].(string)}
	}
	anna, bob := token("anna"), token("bob")

	code, file := x.upload(t, anna, "plan.pdf", "application/pdf", "%PDF-1.7 anna's plan")
	if code != http.StatusCreated {
		t.Fatalf("upload: %d %v", code, file)
	}
	x.d.v1GrantWrites.Wait()
	x.d.v1Uploads = v1UploadGrants{}

	attach := func(who map[string]string) (int, map[string]any) {
		rec, out := x.do(t, "POST", "/v1/conversations", who, `{"agent":"no-such-agent","attachments":[{"hash":"`+file["hash"].(string)+`","name":"plan.pdf"}]}`)
		return rec.Code, out
	}
	if code, out := attach(anna); code == http.StatusUnprocessableEntity {
		t.Fatalf("a file uploaded before a restart was refused after it, its grant must be stored: %v", out)
	}
	if code, out := attach(bob); code != http.StatusUnprocessableEntity || fieldsOf(out)["attachments"] == nil {
		t.Fatalf("another user used a file because its hash is known: %d %v", code, out)
	}
	x.d.gdb.Model(&models.PublicUploadGrant{}).Where("1 = 1").Update("granted_at", time.Now().UTC().Add(-v1UploadGrantTTL-time.Minute))
	x.d.v1Uploads = v1UploadGrants{}
	if code, out := attach(anna); code != http.StatusUnprocessableEntity {
		t.Fatalf("a grant older than 24 hours was still honoured: %d %v", code, out)
	}
}
