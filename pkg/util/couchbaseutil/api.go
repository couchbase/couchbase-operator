/*
Copyright 2020-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package couchbaseutil

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/couchbase/couchbase-operator/pkg/errors"
	"github.com/couchbase/couchbase-operator/pkg/util/retryutil"
	"github.com/couchbase/couchbase-operator/pkg/util/urlencoding"
	"github.com/go-logr/logr"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

var log = logf.Log.WithName("api")

var (
	ErrTypeError   = fmt.Errorf("unsupported type")
	ErrMemberError = fmt.Errorf("member error")
)

// Certificate and key used by TLS client authentication.
type TLSClientAuth struct {
	// PEM encoded certificate
	Cert []byte

	// PEM encoded private key
	Key []byte
}

// TLS Authentication parameters.
type TLSAuth struct {
	// PEM encoded CA certificate
	CACert []byte

	// RootCAs allows a pool of CAs to be used to verify when
	// we have multiple specified, and have no idea which to use.
	RootCAs [][]byte

	// Optional client authentication
	ClientAuth *TLSClientAuth
}

// Client is a structure which encapsulates HTTP API access to a
// Client cluster.
type Client struct {
	// username is used in basic HTTP authorization
	username string

	// password is used in basic HTTP authorization
	password string

	// tls, if set, specifies the client certificate chain and private keys
	// for mutual verification.  It also contains at least a CA certificate
	// to authenticate the server is trustworthy
	tls *TLSAuth

	// Client is a persistent connection pool to be used by all endpoints
	// associated with this connection context.  It will become invalid
	// if any parameters used in the TLS handshake, or HTTP UUID check
	// are updated.
	// We export it to allow for mocking.
	Client HTTPClient

	// ctx is the context used to cancel requests.
	ctx context.Context

	// cluster is the cluster name for logging.
	cluster string

	log logr.Logger
}

// New creates a new Client HTTP(S) API client and initializes the
// HTTP connection pool.
func New(ctx context.Context, cluster, username, password string, logger logr.Logger) *Client {
	c := &Client{
		ctx:      ctx,
		cluster:  cluster,
		username: username,
		password: password,
	}

	if logger.GetSink() == nil {
		c.log = log
	} else {
		c.log = logger.WithName("api")
	}

	c.makeClient()

	return c
}

type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
	CloseIdleConnections()
}

func (c *Client) SetPassword(password string) {
	c.password = password
}

// SetTLS updates the client TLS settings.  Creates a new client object to
// flush existing persistent connections.
func (c *Client) SetTLS(tls *TLSAuth) {
	c.tls = tls
	c.makeClient()
}

// GetTLS returns the TLS configuration in use by the c.
func (c *Client) GetTLS() *TLSAuth {
	return c.tls
}

// CloseIdleConnections forces all TCP sessions with Client to terminate, as
// it will sometime prioritize keeping a client happy rather than being in the
// correct state.
func (c *Client) CloseIdleConnections() {
	c.Client.CloseIdleConnections()
}

// redactedBody is logged in place of a sensitive request body.
const redactedBody = "**********"

// RequestMethod is a common HTTP call.
type RequestMethod func(*Client, *Request, string) error

// Request is a one time request against the Client API.
type Request struct {
	// method is the API routine to use, analogous to GET, POST etc.
	method RequestMethod

	// host is the function used to extract the HTTP host URL from a
	// member.  If nil this defaults to ClientURL.
	Host func(Member) string

	// path is the HTTP path to call.
	Path string

	// body is the request body.
	Body []byte

	// result is the unmarshalled response body.
	Result interface{}

	// timeout is the duration to allow retries for.
	timeout time.Duration

	// err records any errors during the request build process.
	err error

	// Authenticate sends the admin username/password.
	Authenticate bool

	// sensitive keeps the body out of the logs.
	sensitive bool
}

// NewRequest is a terse way of creating an API request.
func NewRequest(method RequestMethod, path string, body []byte, result interface{}) *Request {
	return &Request{
		method:       method,
		Path:         path,
		Body:         body,
		Result:       result,
		Authenticate: true,
	}
}

// NewRequestError is how to return an error in a builder chain.  It will be picked
// up by Do and reported then.
func NewRequestError(err error) *Request {
	return &Request{
		err: err,
	}
}

// InPlaintext forces the API requests to be in plaintext.  This is used
// for initial calls to server before TLS is configured, and therefore
// we inhibit the passing of admin credentials to avoid a leak.  If you ever
// need to change this, think long and hard about your life.
func (r *Request) InPlaintext() *Request {
	r.Host = Member.GetHostURLPlaintext
	r.Authenticate = false

	return r
}

// Sensitive marks the request body as secret, so it is never logged.
func (r *Request) Sensitive() *Request {
	r.sensitive = true

	return r
}

// logBody returns the body as it may be logged.
func (r *Request) logBody() []byte {
	if r.sensitive && r.Body != nil {
		return []byte(redactedBody)
	}

	return r.Body
}

// RetryFor repeats the API call for a certain amount of time until it
// succeeds.
func (r *Request) RetryFor(timeout time.Duration) *Request {
	r.timeout = timeout
	return r
}

// On executes the API call request against the given hosts.
// The targets may be a member set, a member or an explicit string.
func (r *Request) On(client *Client, target interface{}) error {
	// Something bad happened during request building, most likely
	// marshalling data.
	if r.err != nil {
		return r.err
	}

	// Set a default address resolution function if none is specified.
	if r.Host == nil {
		r.Host = Member.GetHostURL
	}

	// Translate the specified targets into a list of hosts.
	hosts := []string{}

	switch t := target.(type) {
	case MemberSet:
		for _, member := range t {
			hosts = append(hosts, r.Host(member))
		}
	case Member:
		hosts = append(hosts, r.Host(t))
	case string:
		hosts = append(hosts, t)
	default:
		return fmt.Errorf("%w: unknown target type %v", errors.NewStackTracedError(ErrTypeError), t)
	}

	// Generate a closure to iterate over the hosts trying the call.
	callMembers := func(c *Client, r *Request) error {
		lastError := errors.NewStackTracedError(ErrMemberError)

		for _, host := range hosts {
			if err := r.method(c, r, host); err != nil {
				lastError = err
				continue
			}

			return nil
		}

		return lastError
	}

	call := callMembers

	// Optionally generate another closure to retry the call for a specified
	// amount of time.
	if r.timeout != 0 {
		retryCallMembers := func(c *Client, r *Request) error {
			callback := func() error {
				return callMembers(c, r)
			}

			return retryutil.RetryFor(r.timeout, callback)
		}

		call = retryCallMembers
	}

	return call(client, r)
}

// AddNode adds a new node to an existing Client cluster.
func AddNode(hostname, username, password string, services fmt.Stringer) *Request {
	data := url.Values{}
	data.Set("hostname", hostname)
	data.Set("user", username)
	data.Set("password", password)
	data.Set("services", services.String())

	return NewRequest((*Client).Post, "/controller/addNode", []byte(data.Encode()), nil)
}

// CancelAddNode stops Client server from from attempting to add a node to
// the cluster.
func CancelAddNode(otpNode OTPNode) *Request {
	data := url.Values{}
	data.Set("otpNode", string(otpNode))

	return NewRequest((*Client).Post, "/controller/ejectNode", []byte(data.Encode()), nil)
}

// GetPoolsDefault returns the default cluster pool information.
// This is the dumping ground for most cluster information.
func GetPoolsDefault(clusterInfo *ClusterInfo) *Request {
	return NewRequest((*Client).Get, "/pools/default", nil, clusterInfo)
}

// SetPoolsDefault sets cluster wide configuration, and probably needs a proper
// name rather than going off what server says.
func SetPoolsDefault(defaults *PoolsDefaults) *Request {
	data, err := urlencoding.Marshal(defaults)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/pools/default", data, nil)
}

// SetServices initializes the node with the set of services we expect it to be
// runnning.
func SetServices(services ServiceList) *Request {
	data := url.Values{}
	data.Set("services", services.String())

	return NewRequest((*Client).Post, "/node/controller/setupServices", []byte(data.Encode()), nil)
}

// SetWebSettings actually sets a username and password.
func SetWebSettings(username, password string, port int) *Request {
	data := url.Values{}
	data.Set("username", username)
	data.Set("password", password)
	data.Set("port", strconv.Itoa(port))

	return NewRequest((*Client).Post, "/settings/web", []byte(data.Encode()), nil)
}

// GetPools returns information about all cluster pools, this is
// just information about Client server and the cluster in general.
func GetPools(info *PoolsInfo) *Request {
	return NewRequest((*Client).Get, "/pools", nil, info)
}

// ListTasks lists all asynchronous tasks on the server.
func ListTasks(tasks *TaskList) *Request {
	return NewRequest((*Client).Get, "/pools/default/tasks", nil, tasks)
}

// SetHostname sets the hostname of a node.
func SetHostname(hostname string) *Request {
	data := url.Values{}
	data.Set("hostname", hostname)

	return NewRequest((*Client).Post, "/node/controller/rename", []byte(data.Encode()), nil)
}

// SetStoragePaths sets the storage paths of a node.
func SetStoragePaths(dataPath, indexPath string, analyticsPaths []string) *Request {
	data := url.Values{}
	data.Set("path", dataPath)
	data.Set("index_path", indexPath)

	for _, path := range analyticsPaths {
		data.Add("cbas_path", path)
	}

	return NewRequest((*Client).Post, "/nodes/self/controller/settings", []byte(data.Encode()), nil)
}

// Rebalance starts a rebalance on a node.
func Rebalance(known, eject OTPNodeList) *Request {
	data := url.Values{}
	data.Set("ejectedNodes", strings.Join(eject.StringSlice(), ","))
	data.Set("knownNodes", strings.Join(known.StringSlice(), ","))

	return NewRequest((*Client).Post, "/controller/rebalance", []byte(data.Encode()), nil)
}

func RebalanceChangeServices(known, eject OTPNodeList, topology map[ServiceName]OTPNodeList) *Request {
	data := url.Values{}
	data.Set("ejectedNodes", strings.Join(eject.StringSlice(), ","))
	data.Set("knownNodes", strings.Join(known.StringSlice(), ","))

	for service, nodes := range topology {
		data.Set("topology["+string(service)+"]", strings.Join(nodes.StringSlice(), ","))
	}

	return NewRequest((*Client).Post, "/controller/rebalance", []byte(data.Encode()), nil)
}

// StopRebalance attempts to stop an in-progress rebalance.
func StopRebalance() *Request {
	data := url.Values{}
	data.Set("allowUnsafe", "true")

	return NewRequest((*Client).Post, "/controller/stopRebalance", []byte(data.Encode()), nil)
}

// GetRebalanceProgress gets the progress of any rebalances in the cluster.
func GetRebalanceProgress(progress *RebalanceProgress) *Request {
	return NewRequest((*Client).Get, "/pools/default/rebalanceProgress", nil, progress)
}

func CreateSampleBucket(bucketName string) *Request {
	marshalledName, err := json.Marshal([]string{bucketName})
	if err != nil {
		return nil
	}

	return NewRequest((*Client).Post, "/sampleBuckets/install", marshalledName, nil)
}

// CreateBucket creates a new bucket.
func CreateBucket(bucket *Bucket) *Request {
	params := bucket.FormEncode(false, false)

	return NewRequest((*Client).Post, "/pools/default/buckets", params, nil)
}

// DeleteBucket deletes an existing bucket.
func DeleteBucket(name string) *Request {
	return NewRequest((*Client).Delete, "/pools/default/buckets/"+name, nil, nil)
}

// UpdateBucket updates an existing bucket.
func UpdateBucket(bucket *Bucket) *Request {
	params := bucket.FormEncode(true, false)

	return NewRequest((*Client).Post, "/pools/default/buckets/"+bucket.BucketName, params, nil)
}

// UpdateBucketDuringMigration updates a bucket during storage backend migration.
// Only sends fields that the server allows during migration: storageBackend, evictionPolicy, and ramQuota.
func UpdateBucketDuringMigration(bucket *Bucket) *Request {
	params := bucket.FormEncode(true, true)

	return NewRequest((*Client).Post, "/pools/default/buckets/"+bucket.BucketName, params, nil)
}

// ListBuckets lists all buckets on the system.
func ListBuckets(buckets *BucketList) *Request {
	return NewRequest((*Client).Get, "/pools/default/buckets/", nil, buckets)
}

// ListBucketStatuses lists all bucket statuses on the system.
func ListBucketStatuses(buckets *BucketStatusList) *Request {
	return NewRequest((*Client).Get, "/pools/default/buckets/", nil, buckets)
}

// SetAutoFailoverSettings sets auto failover settings.
func SetAutoFailoverSettings(settings *AutoFailoverSettings) *Request {
	data, err := urlencoding.Marshal(settings)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/settings/autoFailover", data, nil)
}

// GetAutoFailoverSettings gets auto failover settings.
func GetAutoFailoverSettings(settings *AutoFailoverSettings) *Request {
	return NewRequest((*Client).Get, "/settings/autoFailover", nil, settings)
}

// GetIndexSettings gets index settings.
func GetIndexSettings(settings *IndexSettings) *Request {
	return NewRequest((*Client).Get, "/settings/indexes", nil, settings)
}

// SetIndexSettings sets index settings.
func SetIndexSettings(settings *IndexSettings) *Request {
	data, err := urlencoding.Marshal(settings)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/settings/indexes", data, nil)
}

// GetAuditSettings retrieves the audit settings, shockingly.
func GetAuditSettings(settings *AuditSettings) *Request {
	return NewRequest((*Client).Get, "/settings/audit", nil, settings)
}

// SetAuditSettings sets audit settings.
func SetAuditSettings(settings AuditSettings) *Request {
	// Audit REST API is a PITA so we use a custom marshalling method to cope with it.
	// It requires the use of an empty key, not an empty array for the disabled settings if you want to disable all ids/users.
	// This fails, the default JSON encoding for an empty array without omit empty (which just removes the key entirely):
	// curl ... settings/audit \
	// 	-d auditdEnabled=true \
	// 	-d rotateSize=1024 \
	// 	-d disabled="[]" | jq
	// {
	// 	"errors": {
	// 		"disabled": "All event id's must be integers"
	// 	}
	// }
	// This is correct:
	// 	curl ... settings/audit \
	// 		-d auditdEnabled=true \
	// 		-d rotateSize=1024 \
	// 		-d disabled= | jq
	// Similarly the arrays have to be non-JSON ones and CSVs so no [] delimiters
	// For users it is even worse, the POST request requires a CSV string but the GET response provides an array of structs:
	// curl ... POST ... \
	// -d disabledUsers=@eventing/local
	// curl ... GET ...
	// {..."disabledUsers":[{"name":"@eventing","domain":"local"}],...}
	data := url.Values{}
	data.Set("auditdEnabled", BoolAsStr(settings.Enabled))
	data.Set("logPath", settings.LogPath)
	data.Set("rotateInterval", IntToStr(settings.RotateInterval))
	data.Set("rotateSize", IntToStr(settings.RotateSize))

	// Deal with the non-standard CSV nonsense required by the audit REST API
	eventsCSV := ""
	for _, i := range settings.DisabledEvents {
		if eventsCSV != "" {
			eventsCSV += ","
		}

		eventsCSV += strconv.Itoa(i)
	}

	data.Set("disabled", eventsCSV)

	// And now the custom struct array to a CSV
	usersCSV := ""
	for _, u := range settings.DisabledUsers {
		if usersCSV != "" {
			usersCSV += ","
		}

		usersCSV += u.Name + "/" + u.Domain
	}

	data.Set("disabledUsers", usersCSV)

	if settings.PruneAge != nil {
		data.Set("pruneAge", IntToStr(int(*settings.PruneAge)))
	}

	return NewRequest((*Client).Post, "/settings/audit", []byte(data.Encode()), nil)
}

// GetNodesSelf returns information about the called node.
func GetNodesSelf(node *NodeInfo) *Request {
	return NewRequest((*Client).Get, "/nodes/self", nil, node)
}

// GetClusterCACert gets the cluster CA certificate.
func GetClusterCACert(certificate *[]byte) *Request {
	return NewRequest((*Client).Get, "/pools/default/certificate", nil, certificate)
}

// SetClusterCACert sets the cluster CA certificate.
func SetClusterCACert(certificate []byte) *Request {
	return NewRequest((*Client).PostNoContentType, "/controller/uploadClusterCA", certificate, nil)
}

// LoadCAs loads all CAs in the inbox (7.1+ only).
func LoadCAs() *Request {
	return NewRequest((*Client).PostNoContentType, "/node/controller/loadTrustedCAs", []byte{}, nil)
}

// ListCAs lists all installed CAs (7.1+ only).
func ListCAs(ca *TrustedCAList) *Request {
	return NewRequest((*Client).Get, "/pools/default/trustedCAs", nil, ca)
}

// DeleteCA removes the requested CA from the cluster (7.1+ only).
func DeleteCA(id int) *Request {
	return NewRequest((*Client).Delete, fmt.Sprintf("/pools/default/trustedCAs/%d", id), nil, nil)
}

// ReloadNodeCert causes server to reload the server certificate chain and key from disk.
func ReloadNodeCert(settings *PrivateKeyPassphraseSettings) *Request {
	data := []byte{}

	if settings != nil {
		var err error

		data, err = json.Marshal(settings)
		if err != nil {
			return NewRequestError(err)
		}
	}

	return NewRequest((*Client).PostJSON, "/node/controller/reloadCertificate", data, nil)
}

// ReloadClientCert causes server to reload the internal client certificate chain and key
// from disk (inbox client_chain.pem / client_pkey.key). Couchbase Server 7.6+ only
// (introduced by MB-47905).
func ReloadClientCert(settings *PrivateKeyPassphraseSettings) *Request {
	data := []byte{}

	if settings != nil {
		var err error

		data, err = json.Marshal(settings)
		if err != nil {
			return NewRequestError(err)
		}
	}

	return NewRequest((*Client).PostJSON, "/node/controller/reloadClientCertificate", data, nil)
}

// NodeCertificate describes a node's certificate as returned by the per-node certificate
// listing endpoints (e.g. /pools/default/certificates/client).
type NodeCertificate struct {
	Node    string `json:"node"`
	Subject string `json:"subject"`
	PEM     string `json:"pem"`
}

// NodeCertificateList is the response from the per-node certificate listing endpoints.
type NodeCertificateList []NodeCertificate

// GetClientCertificates lists the internal client certificate currently in use on each node
// (7.1+). Used to decide whether an uploaded client certificate still needs reloading.
func GetClientCertificates(certs *NodeCertificateList) *Request {
	return NewRequest((*Client).Get, "/pools/default/certificates/client", nil, certs)
}

// GetClientCertAuth gets client certificate authentication settings.
func GetClientCertAuth(cAuth *ClientCertAuth) *Request {
	return NewRequest((*Client).Get, "/settings/clientCertAuth", nil, cAuth)
}

// SetClientCertAuth sets client certificate authentication settings.
func SetClientCertAuth(settings *ClientCertAuth) *Request {
	data, err := json.Marshal(settings)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).PostJSON, "/settings/clientCertAuth", data, nil)
}

// GetSettingsStats gets some settings to do with stats.
func GetSettingsStats(stats *SettingsStats) *Request {
	return NewRequest((*Client).Get, "/settings/stats", nil, stats)
}

// SetSettingsStats sets some settings to do with stats.
func SetSettingsStats(stats *SettingsStats) *Request {
	data, err := urlencoding.Marshal(stats)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/settings/stats", data, nil)
}

// GetNodeServices lists service ports for all nodes in the system.
func GetNodeServices(nodeServices *NodeServices) *Request {
	return NewRequest((*Client).Get, "/pools/default/nodeServices", nil, nodeServices)
}

// SetAlternateAddressesExternal gets the alternate addresess for this node.
func SetAlternateAddressesExternal(addresses *AlternateAddressesExternal) *Request {
	data, err := urlencoding.Marshal(addresses)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Put, "/node/controller/setupAlternateAddresses/external", data, nil)
}

// DeleteAlternateAddressesExternal deletes all alternate addresses for this node.
func DeleteAlternateAddressesExternal() *Request {
	return NewRequest((*Client).Delete, "/node/controller/setupAlternateAddresses/external", nil, nil)
}

// ListServerGroups lists all server groups on the system.
func ListServerGroups(serverGroups *ServerGroups) *Request {
	return NewRequest((*Client).Get, "/pools/default/serverGroups", nil, serverGroups)
}

// CreateServerGroup creates a new server group.
func CreateServerGroup(name string) *Request {
	data := url.Values{}
	data.Set("name", name)

	return NewRequest((*Client).Post, "/pools/default/serverGroups", []byte(data.Encode()), nil)
}

// UpdateServerGroups updates all server groups on the system.
func UpdateServerGroups(revision string, groups *ServerGroupsUpdate) *Request {
	data, err := json.Marshal(groups)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).PutJSON, fmt.Sprintf("/pools/default/serverGroups?rev=%s", revision), data, nil)
}

// SetRecoveryType sets the recovery type for a specific node.
func SetRecoveryType(otpNode OTPNode, recoveryType RecoveryType) *Request {
	data := url.Values{}
	data.Set("otpNode", string(otpNode))
	data.Set("recoveryType", string(recoveryType))

	return NewRequest((*Client).Post, "/controller/setRecoveryType", []byte(data.Encode()), nil)
}

// GetAutoCompactionSettings gets the auto compaction settings for the cluster.
func GetAutoCompactionSettings(r *AutoCompactionSettings) *Request {
	return NewRequest((*Client).Get, "/settings/autoCompaction", nil, r)
}

// SetAutoCompactionSettings sets the auto compaction settings for the cluster.
func SetAutoCompactionSettings(r *AutoCompactionSettings) *Request {
	data, err := urlencoding.Marshal(r)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/controller/setAutoCompaction", data, nil)
}

// ListRemoteClusters lists all XDCR remote clusters.
func ListRemoteClusters(r *RemoteClusters) *Request {
	return NewRequest((*Client).Get, "/pools/default/remoteClusters", nil, r)
}

// CreateRemoteCluster creates a new XDCR remote cluster.
func CreateRemoteCluster(r *RemoteCluster) *Request {
	data, err := urlencoding.Marshal(r)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/pools/default/remoteClusters", data, nil)
}

// UpdateRemoteCluster updates an existing XDCR remote cluster.
func UpdateRemoteCluster(r *RemoteCluster) *Request {
	data, err := urlencoding.Marshal(r)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, fmt.Sprintf("/pools/default/remoteClusters/%s", r.Name), data, nil)
}

// StageRemoteClusterCredentials stages credentials rather than applying them, so the server
// promotes them once the ones in use stop authenticating.  Couchbase Server 8.5+.
func StageRemoteClusterCredentials(r *RemoteCluster) *Request {
	data, err := urlencoding.Marshal(&r.RemoteClusterCredentials)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, fmt.Sprintf("/pools/default/remoteClusters/%s", r.Name), append(data, "&stage=true"...), nil)
}

// DeleteRemoteCluster deletes an XDCR remote cluster.
func DeleteRemoteCluster(r *RemoteCluster) *Request {
	return NewRequest((*Client).Delete, fmt.Sprintf("/pools/default/remoteClusters/%s", r.Name), nil, nil)
}

// PreCheckXDCR sends a request to check the XDCR connections.
// NOTE: You will need to watch the response to make sure the task completes successfully.
func PreCheckXDCR(r *RemoteCluster, xdcrConnectionPreCheckResponse *XDCRConnectionPreCheckResponse) *Request {
	data, err := urlencoding.Marshal(r)

	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/xdcr/connectionPreCheck", data, xdcrConnectionPreCheckResponse)
}

func CheckXDCRCheckTask(response XDCRConnectionPreCheckResponse, s *XdcrConnectionCheckResponse) *Request {
	taskID := response.TaskID

	return NewRequest((*Client).Get, fmt.Sprintf("/xdcr/connectionPreCheck?taskId=%s", taskID), nil, s)
}

// GetReplicationSettings helps manage the utter horror show that is XDCR
// replications.
func GetReplicationSettings(s *ReplicationSettings, uuid, from, to string) *Request {
	return NewRequest((*Client).Get, "/settings/replications/"+url.PathEscape(uuid+"/"+from+"/"+to), nil, s)
}

// CreateReplication creates an XDCR replication between clusters.
func CreateReplication(r *Replication) *Request {
	data, err := urlencoding.Marshal(r)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/controller/createReplication", data, nil)
}

// UpdateReplication updates the parts of an XDCR replication that can be updated.
func UpdateReplication(r *Replication, uuid, from, to string) *Request {
	data, err := urlencoding.Marshal(r)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/settings/replications/"+url.PathEscape(uuid+"/"+from+"/"+to), data, nil)
}

// GetXDCRGlobalSettings returns cluster-wide XDCR settings.
func GetXDCRGlobalSettings(s *XDCRGlobalSettings) *Request {
	return NewRequest((*Client).Get, "/settings/replications", nil, s)
}

// SetXDCRGlobalSettings sets cluster-wide XDCR settings. Only non-empty fields are sent.
func SetXDCRGlobalSettings(s *XDCRGlobalSettings) *Request {
	data, err := urlencoding.Marshal(s)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/settings/replications", data, nil)
}

// UpdateReplicationSettings partially updates per-replication settings at the XDCR settings endpoint.
func UpdateReplicationSettings(s *ReplicationSettings, uuid, from, to string) *Request {
	data, err := urlencoding.Marshal(s)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/settings/replications/"+url.PathEscape(uuid+"/"+from+"/"+to), data, nil)
}

// DeleteReplication deletes an existing XDCR replication between clusters.
func DeleteReplication(uuid, from, to string) *Request {
	return NewRequest((*Client).Delete, "/controller/cancelXDCR/"+url.PathEscape(uuid+"/"+from+"/"+to), nil, nil)
}

// ListUsers lists all users on the cluster.
func ListUsers(users *UserList) *Request {
	return NewRequest((*Client).Get, "/settings/rbac/users", nil, users)
}

// serviceRolesPath is where the roles granted to a service itself are read and written.
func serviceRolesPath(service string) string {
	return "/settings/rbac/services/" + url.PathEscape(service) + "/roles"
}

// GetServiceRoles reads the roles granted to a service.
func GetServiceRoles(service string, roles *ServiceRoles) *Request {
	return NewRequest((*Client).Get, serviceRolesPath(service), nil, roles)
}

// SetServiceRoles replaces the roles granted to a service, so the caller has to include every
// role it wants the service to keep.
func SetServiceRoles(service string, roles []string) *Request {
	data := url.Values{}
	data.Set("roles", strings.Join(roles, ","))

	return NewRequest((*Client).Put, serviceRolesPath(service), []byte(data.Encode()), nil)
}

// credentialsPath is the credential store.
const credentialsPath = "/settings/credentials"

func credentialPath(id string) string {
	return credentialsPath + "/" + url.PathEscape(id)
}

// ListCredentials lists the credentials in the store, with their secret fields redacted.
func ListCredentials(credentials *CredentialList) *Request {
	return NewRequest((*Client).Get, credentialsPath, nil, credentials)
}

// CreateCredential stores a new credential.
func CreateCredential(id string, credential *Credential) *Request {
	body, err := json.Marshal(credential)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).PostJSON, credentialPath(id), body, nil).Sensitive()
}

// UpdateCredential replaces a stored credential.
func UpdateCredential(id string, credential *Credential) *Request {
	body, err := json.Marshal(credential)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).PutJSON, credentialPath(id), body, nil).Sensitive()
}

// DeleteCredential removes a stored credential, and with it every grant that names it.
func DeleteCredential(id string) *Request {
	return NewRequest((*Client).Delete, credentialPath(id), nil, nil)
}

// CreateUser creates a new user.
func CreateUser(user *User) *Request {
	params := user.FormEncode()

	return NewRequest((*Client).Put, fmt.Sprintf("/settings/rbac/users/%v/%v", user.Domain, user.ID), params, nil)
}

// DeleteUser deletes a user.
func DeleteUser(user *User) *Request {
	return NewRequest((*Client).Delete, fmt.Sprintf("/settings/rbac/users/%v/%v", user.Domain, user.ID), nil, nil)
}

// GetUser gets a named user.
func GetUser(id string, domain AuthDomain, user *User) *Request {
	return NewRequest((*Client).Get, fmt.Sprintf("/settings/rbac/users/%v/%v", domain, id), nil, user)
}

// ListGroups lists all groups.
func ListGroups(groups *GroupList) *Request {
	return NewRequest((*Client).Get, "/settings/rbac/groups", nil, &groups)
}

// CreateGroup creates a new group.
func CreateGroup(group *Group) *Request {
	roles := RolesToStr(group.Roles)

	data := url.Values{}
	data.Set("roles", strings.Join(roles, ","))
	data.Set("description", group.Description)
	data.Set("ldap_group_ref", group.LDAPGroupRef)

	return NewRequest((*Client).Put, fmt.Sprintf("/settings/rbac/groups/%v", group.ID), []byte(data.Encode()), nil)
}

// DeleteGroup deletes a group.
func DeleteGroup(group *Group) *Request {
	return NewRequest((*Client).Delete, fmt.Sprintf("/settings/rbac/groups/%v", group.ID), nil, nil)
}

// GetGroup gets a named group.
func GetGroup(id string, group *Group) *Request {
	return NewRequest((*Client).Get, fmt.Sprintf("/settings/rbac/groups/%v", id), nil, group)
}

// GetLDAPSettings gets the LDAP settings for the cluster.
func GetLDAPSettings(settings *LDAPSettings) *Request {
	return NewRequest((*Client).Get, "/settings/ldap", nil, settings)
}

// SetLDAPSettings sets the LDAP settings for the cluster.
func SetLDAPSettings(settings *LDAPSettings) *Request {
	params, err := settings.FormEncode()
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/settings/ldap", params, nil)
}

// GetLDAPConnectivityStatus gets the connectivity status with the LDAP service.
func GetLDAPConnectivityStatus(status *LDAPStatus) *Request {
	data := url.Values{}

	return NewRequest((*Client).Post, "/settings/ldap/validate/connectivity", []byte(data.Encode()), status)
}

// GetSecuritySettings gets the cluster security settings.
func GetSecuritySettings(s *SecuritySettings) *Request {
	return NewRequest((*Client).Get, "/settings/security", nil, s)
}

// SetSecuritySettings sets the cluster security settings.
func SetSecuritySettings(s *SecuritySettings) *Request {
	// Because, this API accepts cipherSuites in the form ["suite_1", "suite_2"], with "".
	cipherSuites := []string{}
	for _, cs := range s.CipherSuites {
		cipherSuites = append(cipherSuites, fmt.Sprintf(`"%s"`, cs))
	}

	s.CipherSuites = cipherSuites

	data, err := urlencoding.Marshal(s)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/settings/security", data, nil)
}

// SetNodeNetworkConfiguration sets the network configuration settings for a node.
func SetNodeNetworkConfiguration(s *NodeNetworkConfiguration) *Request {
	data, err := urlencoding.Marshal(s)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/node/controller/setupNetConfig", data, nil)
}

// EnableExternalListener enables a listener (probably an API port, for a specific protocol for a node).
func EnableExternalListener(s *ListenerConfiguration) *Request {
	data, err := urlencoding.Marshal(s)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/node/controller/enableExternalListener", data, nil)
}

func DisableExternalListener(s *ListenerConfiguration) *Request {
	data, err := urlencoding.Marshal(s)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/node/controller/disableExternalListener", data, nil)
}

func DisableUnusedExternalListeners() *Request {
	return NewRequest((*Client).Post, "/node/controller/disableUnusedExternalListeners", nil, nil)
}

func GetRunningTasks(runningTasks *RunningTasks) *Request {
	return NewRequest((*Client).Get, "/pools/default/tasks", nil, runningTasks)
}

// GracefulFailover will start a graceful failover of a set of OTPNodes.
// NOTE: You will have to poll the tasks API to watch the status of the failover.
func GracefulFailover(otpNodeList OTPNodeList) *Request {
	data := url.Values{}
	for _, otpNode := range otpNodeList {
		data.Add("otpNode", string(otpNode))
	}

	return NewRequest((*Client).Post, "/controller/startGracefulFailover", []byte(data.Encode()), nil)
}

// Failover forces a down node to go into the failed state so the operator can start to recover it.
// THIS IS VERY DANGEROUS AND CAN DESTROY A USER'S DATASET.  ONLY USE IF YOU KNOW WHAT YOU ARE
// DOING.  AND I REALLY REALLY MEAN IT.
func Failover(otpNodes OTPNodeList, unsafe bool) *Request {
	data := url.Values{}

	for _, otpNode := range otpNodes {
		data.Add("otpNode", string(otpNode))
	}

	if unsafe {
		data.Add("allowUnsafe", "true")
	}

	return NewRequest((*Client).Post, "/controller/failOver", []byte(data.Encode()), nil)
}

// ChangePassword changes the password for the current user, in our case, admin.
func ChangePassword(password string) *Request {
	data := url.Values{}
	data.Add("password", password)

	return NewRequest((*Client).Post, "/controller/changePassword", []byte(data.Encode()), nil)
}

// GetQuerySettings returns settings for the query service.
func GetQuerySettings(settings *QuerySettings) *Request {
	return NewRequest((*Client).Get, "/settings/querySettings", nil, settings)
}

// SetQuerySettings sets settings for the query service.
func SetQuerySettings(settings *QuerySettings) *Request {
	data, err := urlencoding.Marshal(settings)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/settings/querySettings", data, nil)
}

// GetMemcachedGlobalSettings returns stuff like reader/writer threads.
func GetMemcachedGlobalSettings(settings *MemcachedGlobals) *Request {
	return NewRequest((*Client).Get, "/pools/default/settings/memcached/global", nil, settings)
}

// GetAnalyticsSettings gets analytic service settings.
func GetAnalyticsSettings(settings *AnalyticsSettings) *Request {
	return NewRequest((*Client).Get, "/settings/analytics", nil, settings)
}

// SetAnalyticsSettings sets analytic service settings.
func SetAnalyticsSettings(settings *AnalyticsSettings) *Request {
	data, err := urlencoding.Marshal(settings)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/settings/analytics", data, nil)
}

// SetMemcachedGlobalSettings sets stuff like reader/writer threads.
func SetMemcachedGlobalSettings(settings *MemcachedGlobals) *Request {
	data, err := urlencoding.Marshal(settings)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/pools/default/settings/memcached/global", data, nil)
}

// ListScopes is a misnomer as this returns literally everything, there is no method
// to list collections.
func ListScopes(bucket string, scopes *ScopeList) *Request {
	return NewRequest((*Client).Get, fmt.Sprintf("/pools/default/buckets/%s/scopes", bucket), nil, scopes)
}

func CreateScope(bucket, scope string) *Request {
	data := url.Values{}
	data.Add("name", scope)

	return NewRequest((*Client).Post, fmt.Sprintf("/pools/default/buckets/%s/scopes", bucket), []byte(data.Encode()), nil)
}

func DeleteScope(bucket, scope string) *Request {
	return NewRequest((*Client).Delete, fmt.Sprintf("/pools/default/buckets/%s/scopes/%s", bucket, scope), nil, nil)
}

func CreateCollection(bucket, scope string, collection Collection) *Request {
	data, err := urlencoding.Marshal(collection)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, fmt.Sprintf("/pools/default/buckets/%s/scopes/%s/collections", bucket, scope), data, nil)
}

func PatchCollection(bucket, scope string, collection Collection) *Request {
	// only mutation field is mutable
	data, err := urlencoding.Marshal(CollectionPatchRequest{History: collection.History, MaxTTL: collection.MaxTTL})
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Patch, fmt.Sprintf("/pools/default/buckets/%s/scopes/%s/collections/%s", bucket, scope, collection.Name), data, nil)
}

func DeleteCollection(bucket, scope, collection string) *Request {
	return NewRequest((*Client).Delete, fmt.Sprintf("/pools/default/buckets/%s/scopes/%s/collections/%s", bucket, scope, collection), nil, nil)
}

// GetStatsRangeAvgMetrics returns stats range metrics for couchbase services.
func GetStatsRangeAvgMetrics(service string, metrics *StatsRangeMetrics) *Request {
	metricName := ""

	switch service {
	case "index":
		metricName = "/index_total_disk_size"
	case "data":
		metricName = "/couch_docs_actual_disk_size"
	case "views":
		metricName = "/couch_views_actual_disk_size"
	}

	return NewRequest((*Client).Get, "/pools/default/stats/range"+metricName+"/avg?start=-10&step=10", nil, metrics)
}

// GetBucketThrottleHardLimits returns the throttleHardLimit memcached is using for the bucket,
// one entry for each data node.
func GetBucketThrottleHardLimits(bucket string, metrics *StatsRangeMetrics) *Request {
	return NewRequest((*Client).Get, "/pools/default/stats/range/kv_throttle_hard_limit?bucket="+url.QueryEscape(bucket)+"&start=-10&step=10", nil, metrics)
}

func GetTerseClusterInfo(clusterInfo *TerseClusterInfo) *Request {
	return NewRequest((*Client).Get, "/pools/default/terseClusterInfo", nil, clusterInfo)
}

// GetSystemEvents gets every system event logged since the given time.
func GetSystemEvents(since time.Time, events *SystemEvents) *Request {
	return NewRequest((*Client).Get, "/events?limit=-1&sinceTime="+url.QueryEscape(since.UTC().Format(time.RFC3339)), nil, events)
}

// GetDataSettings gets data service settings.
func GetDataServiceSettings(settings *DataServiceSettings) *Request {
	return NewRequest((*Client).Get, "/settings/dataService", nil, settings)
}

// SetDataServiceSettings sets data service settings.
func SetDataServiceSettings(settings *DataServiceSettings) *Request {
	data, err := urlencoding.Marshal(settings)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/settings/dataService", data, nil)
}

// GetInternalSettings gets the subset of /internalSettings that the operator manages.
func GetInternalSettings(settings *InternalSettings) *Request {
	return NewRequest((*Client).Get, "/internalSettings", nil, settings)
}

// SetInternalSettings sets the subset of /internalSettings that the operator manages. POST to this
// endpoint is a partial update, so only the fields modelled by InternalSettings are affected.
func SetInternalSettings(settings *InternalSettings) *Request {
	data, err := urlencoding.Marshal(settings)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/internalSettings", data, nil)
}

// GetRebalanceSettings gets the cluster's vBucket move concurrency settings.
func GetRebalanceSettings(settings *RebalanceSettings) *Request {
	return NewRequest((*Client).Get, "/settings/rebalance", nil, settings)
}

// SetRebalanceSettings sets the cluster's vBucket move concurrency settings.
func SetRebalanceSettings(settings *RebalanceSettings) *Request {
	data, err := urlencoding.Marshal(settings)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/settings/rebalance", data, nil)
}

func GetResourceManagementSettings(settings *ResourceManagementSettings) *Request {
	return NewRequest((*Client).Get, "/settings/resourceManagement", nil, settings)
}

func SetResourceManagementSettings(settings *ResourceManagementSettings) *Request {
	data, err := json.Marshal(settings)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).PostJSON, "/settings/resourceManagement", data, nil)
}

func GetAppTelemetrySettings(settings *AppTelemetrySettings) *Request {
	return NewRequest((*Client).Get, "/settings/appTelemetry", nil, settings)
}

func SetAppTelemetrySettings(settings *AppTelemetrySettings) *Request {
	data, err := json.Marshal(settings)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).PostJSON, "/settings/appTelemetry", data, nil)
}

func CreateEncryptionKey(key *EncryptionKey) *Request {
	data, err := json.Marshal(key)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).PostJSON, "/settings/encryptionKeys", data, nil)
}

func UpdateEncryptionKey(key *EncryptionKey, keyID int) *Request {
	data, err := json.Marshal(key)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).PutJSON, fmt.Sprintf("/settings/encryptionKeys/%d", keyID), data, nil)
}

// TestEncryptionKey asks the server to try a key on every node without saving
// it. keyID is nil for a new key, otherwise the ID of the key it would replace.
func TestEncryptionKey(key *EncryptionKey, keyID *int) *Request {
	data, err := json.Marshal(key)
	if err != nil {
		return NewRequestError(err)
	}

	if keyID == nil {
		return NewRequest((*Client).PostJSON, "/settings/encryptionKeys/test", data, nil)
	}

	return NewRequest((*Client).PutJSON, fmt.Sprintf("/settings/encryptionKeys/%d/test", *keyID), data, nil)
}

// GetEncryptionAtRestStatus gets how much system data is encrypted, and any warnings.
func GetEncryptionAtRestStatus(status *AllEncryptionAtRestStatus) *Request {
	return NewRequest((*Client).Get, "/settings/security/encryptionAtRest", nil, status)
}

// ListBucketEncryptionStatuses gets how much of each bucket is encrypted.
func ListBucketEncryptionStatuses(buckets *BucketEncryptionStatusList) *Request {
	return NewRequest((*Client).Get, "/pools/default/buckets?skipMap=true", nil, buckets)
}

func ListEncryptionKeys(keys *EncryptionKeyList) *Request {
	return NewRequest((*Client).Get, "/settings/encryptionKeys", nil, keys)
}

func DeleteEncryptionKey(keyID int) *Request {
	return NewRequest((*Client).Delete, fmt.Sprintf("/settings/encryptionKeys/%d", keyID), nil, nil)
}

// encryptionAtRestSettingsPath is the settings endpoint for one kind of system data,
// for example "config", "audit" or "log".
func encryptionAtRestSettingsPath(serverName string) string {
	return "/settings/security/encryptionAtRest/" + url.PathEscape(serverName)
}

// GetEncryptionAtRestSettingsFor gets the encryption at rest settings for one kind of
// system data, named as in the REST path (for example "config", "audit" or "log").
func GetEncryptionAtRestSettingsFor(serverName string, settings *EncryptionAtRestSettings) *Request {
	return NewRequest((*Client).Get, encryptionAtRestSettingsPath(serverName), nil, settings)
}

// UpdateEncryptionAtRestSettingsFor sets the encryption at rest settings for one kind of
// system data, named as in the REST path (for example "config", "audit" or "log").
func UpdateEncryptionAtRestSettingsFor(serverName string, settings *EncryptionAtRestSettings) *Request {
	data, err := json.Marshal(settings)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).PostJSON, encryptionAtRestSettingsPath(serverName), data, nil)
}

// GetSecretsManagement reads where the node gets its master password from.
func GetSecretsManagement(settings *SecretsManagement) *Request {
	return NewRequest((*Client).Get, "/nodes/self/secretsManagement", nil, settings)
}

// SetMasterPasswordScript tells the node to read its master password by running cmd,
// and to keep its keys in keyPath, locked with that password. The node does it
// straight away.
// To change the password, keyPath must be a new file. For example, a node on
// password "one" with keys in one.keys moves to password "two" only if we also
// give it a new file like two.keys. With the same file, the server refuses.
func SetMasterPasswordScript(cmd, keyPath string) *Request {
	data := url.Values{}
	data.Add("encryptionService.passwordSource", MasterPasswordSourceScript)
	data.Add("encryptionService.passwordCmd", cmd)
	data.Add("encryptionService.keyPath", MasterPasswordKeyPathCustom)
	data.Add("encryptionService.customKeyPath", keyPath)

	return NewRequest((*Client).Post, "/node/controller/secretsManagement", []byte(data.Encode()), nil)
}

// SetMasterPasswordDefault puts the node back to no master password, with its keys
// back in their normal file. Both have to be sent together, with only the first, the
// server refuses, because it can't open the custom key file without a password.
func SetMasterPasswordDefault() *Request {
	data := url.Values{}
	data.Add("encryptionService.passwordSource", MasterPasswordSourceEnv)
	data.Add("encryptionService.keyPath", MasterPasswordKeyPathAuto)

	return NewRequest((*Client).Post, "/node/controller/secretsManagement", []byte(data.Encode()), nil)
}

func GetEncryptionAtRestSettings(settings *AllEncryptionAtRestSettings) *Request {
	return NewRequest((*Client).Get, "/settings/security/encryptionAtRest", nil, settings)
}

func GetPasswordPolicySettings(settings *PasswordPolicySettings) *Request {
	return NewRequest((*Client).Get, "/settings/passwordPolicy", nil, settings)
}

func SetPasswordPolicySettings(settings *PasswordPolicySettings) *Request {
	data, err := urlencoding.Marshal(settings)
	if err != nil {
		return NewRequestError(err)
	}

	return NewRequest((*Client).Post, "/settings/passwordPolicy", data, nil)
}

// RotateEncryptionKey triggers rotation of an encryption-at-rest key.
func RotateEncryptionKey(keyID int) *Request {
	return NewRequest((*Client).Post, fmt.Sprintf("/controller/rotateEncryptionKey/%d", keyID), nil, nil)
}

// DropDEKBucket triggers dropping DEKs and re-encrypting data for a bucket.
func DropDEKBucket(bucketName string) *Request {
	return NewRequest((*Client).Post, fmt.Sprintf("/controller/dropEncryptionAtRestDeks/bucket/%s", url.PathEscape(bucketName)), nil, nil)
}

// DropDEKSystem triggers dropping DEKs and re-encrypting system data
// such as audit, configuration, or logs.
func DropDEKSystem(dataType string) *Request {
	return NewRequest((*Client).Post, fmt.Sprintf("/controller/dropEncryptionAtRestDeks/%s", url.PathEscape(dataType)), nil, nil)
}
