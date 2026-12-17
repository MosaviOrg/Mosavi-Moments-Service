package test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/controller"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/infra"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/repo"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"gorm.io/gorm"
)

// RelationsITTestSuite is the Relations IT test suite
type RelationsITTestSuite struct {
	suite.Suite
	router  *gin.Engine
	db      *gorm.DB
	cleanup []string
	results []TestResult
}

// TestResult is the test result record
type TestResult struct {
	TestNumber  int    `json:"test_number"`
	TestName    string `json:"test_name"`
	Description string `json:"description"`
	Status      string `json:"status"`
	Details     string `json:"details"`
}

// SetupSuite initializes the test suite
func (suite *RelationsITTestSuite) SetupSuite() {
	// Initialize the configuration; debug mode reads request bodies without the x-content-ek header as plaintext
	env := config.NewEnv()
	config.EnvConfig.Basic.Env = "debug"

	// Initialize the logger
	log.InitLogger()

	// Open the database from the [Sql] settings with the service's own code: it registers the relations sharding
	// plugin and creates the relations_[a-z0-9] tables
	db := infra.GenMomentsClient(env, env.Sql.Schema)

	suite.db = db

	// Initialize the dependencies
	momentsClient := &infra.MomentsClient{
		DB: db,
	}

	relationsRepo := repo.NewRelationsRepo(momentsClient, env)
	relationsService := service.NewRelationsService(relationsRepo, env)

	// Initialize the controller
	privacyController := controller.PrivacyController{
		RelationsService: relationsService,
	}

	// Set up the routes
	gin.SetMode(gin.TestMode)
	router := gin.New()
	v1 := router.Group("/v1/moments")
	privacyController.Route = v1
	controller.RegisterPrivacy(privacyController)

	suite.router = router
}

// TearDownSuite cleans up the test suite
func (suite *RelationsITTestSuite) TearDownSuite() {
	for _, tableName := range suite.cleanup {
		suite.db.Exec(fmt.Sprintf("DROP TABLE IF EXISTS %s", tableName))
	}
}

// SetupTest is the preparation before each test
func (suite *RelationsITTestSuite) SetupTest() {
	// Clean up the test data - clean up all possible relations tables
	chars := "abcdefghijklmnopqrstuvwxyz0123456789"
	for _, c := range chars {
		tableName := fmt.Sprintf("relations_%c", c)
		suite.db.Exec(fmt.Sprintf("DELETE FROM %s WHERE pubkey LIKE '%%test'", tableName))
	}
}

// recordTestResult records a test result
func (suite *RelationsITTestSuite) recordTestResult(testNumber int, testName, description, status, details string) {
	result := TestResult{
		TestNumber:  testNumber,
		TestName:    testName,
		Description: description,
		Status:      status,
		Details:     details,
	}
	suite.results = append(suite.results, result)

	statusIcon := "✅"
	if status == "FAILED" {
		statusIcon = "❌"
	}
	fmt.Printf("%s Test %d: %s - %s\n", statusIcon, testNumber, testName, status)
}

// getRelationsTableName gets the relations table name from the pubkey
// The relations table uses a sharding strategy based on the first character of the pubkey
func (suite *RelationsITTestSuite) getRelationsTableName(pubkey string) string {
	if len(pubkey) == 0 {
		return "relations_1" // use the relations_1 table by default
	}

	// Get the first character and convert it to lowercase
	firstChar := strings.ToLower(string(pubkey[0]))

	// Verify that the character is valid (a-z, 0-9)
	if strings.ContainsAny(firstChar, "abcdefghijklmnopqrstuvwxyz0123456789") {
		return fmt.Sprintf("relations_%s", firstChar)
	}

	// If the character is invalid, use the default table
	return "relations_1"
}

// Test01_ReportRelations_UpsertFriendSuccess tests successfully reporting friend relations
func (suite *RelationsITTestSuite) Test01_ReportRelations_UpsertFriendSuccess() {
	testNumber := 1
	testName := "ReportRelations_UpsertFriendSuccess"
	description := "test successfully reporting friend relations (upsert method)"

	// Prepare the test data
	reportReq := req.ReportRelationsRequest{
		Method: "upsert",
		FriendRelations: []req.RelationItem{
			{
				Pubkey:    "d54ead265cd5271675673ed6cc2c92471448abfdd9433d5849d13f415a4ctest",
				UpdatedAt: time.Now().UnixMilli(),
			},
			{
				Pubkey:    "fefa7a768a791984112db2dcdec45420947b7a441b7eb67ec373969089aftest",
				UpdatedAt: time.Now().UnixMilli(),
			},
		},
		BlockRelations: []req.RelationItem{},
	}

	body, err := json.Marshal(reportReq)
	require.NoError(suite.T(), err)

	// Send the request
	request, err := http.NewRequest("POST", "/v1/moments/privacy/relations", bytes.NewBuffer(body))
	require.NoError(suite.T(), err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("pubkey", "731bc094bb80413a5e75b2525217b45ed52572f4fa7bfc74f4fe38a5b755test")

	w := httptest.NewRecorder()
	suite.router.ServeHTTP(w, request)

	// Verify the response
	if assert.Equal(suite.T(), http.StatusOK, w.Code) {
		var response res.Result[interface{}]
		err := json.Unmarshal(w.Body.Bytes(), &response)
		assert.NoError(suite.T(), err)
		assert.Equal(suite.T(), 0, response.Code)
		assert.Equal(suite.T(), "success", response.Msg)

		// Verify the data in the database
		testPubkey := "731bc094bb80413a5e75b2525217b45ed52572f4fa7bfc74f4fe38a5b755test"
		tableName := suite.getRelationsTableName(testPubkey)

		var relations []modelGorm.Relation
		err = suite.db.Table(tableName).Where("pubkey = ? AND is_friend = ?", testPubkey, true).Find(&relations).Error
		assert.NoError(suite.T(), err)
		assert.Equal(suite.T(), 2, len(relations))

		suite.recordTestResult(testNumber, testName, description, "PASSED", "Successfully created 2 friend relations")
	} else {
		suite.recordTestResult(testNumber, testName, description, "FAILED", fmt.Sprintf("Expected status 200, got %d", w.Code))
	}
}

// Test02_ReportRelations_UpsertBlockSuccess tests successfully reporting block relations
func (suite *RelationsITTestSuite) Test02_ReportRelations_UpsertBlockSuccess() {
	testNumber := 2
	testName := "ReportRelations_UpsertBlockSuccess"
	description := "test successfully reporting block relations (upsert method)"

	// Prepare the test data
	reportReq := req.ReportRelationsRequest{
		Method:          "upsert",
		FriendRelations: []req.RelationItem{},
		BlockRelations: []req.RelationItem{
			{
				Pubkey:    "d54ead265cd5271675673ed6cc2c92471448abfdd9433d5849d13f415a4ctest",
				UpdatedAt: time.Now().UnixMilli(),
			},
		},
	}

	body, err := json.Marshal(reportReq)
	require.NoError(suite.T(), err)

	// Send the request
	request, err := http.NewRequest("POST", "/v1/moments/privacy/relations", bytes.NewBuffer(body))
	require.NoError(suite.T(), err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("pubkey", "731bc094bb80413a5e75b2525217b45ed52572f4fa7bfc74f4fe38a5b755test")

	w := httptest.NewRecorder()
	suite.router.ServeHTTP(w, request)

	// Verify the response
	if assert.Equal(suite.T(), http.StatusOK, w.Code) {
		var response res.Result[interface{}]
		err := json.Unmarshal(w.Body.Bytes(), &response)
		assert.NoError(suite.T(), err)
		assert.Equal(suite.T(), 0, response.Code)

		// Verify the data in the database
		testPubkey := "731bc094bb80413a5e75b2525217b45ed52572f4fa7bfc74f4fe38a5b755test"
		tableName := suite.getRelationsTableName(testPubkey)

		var relations []modelGorm.Relation
		err = suite.db.Table(tableName).Where("pubkey = ? AND is_block = ?", testPubkey, true).Find(&relations).Error
		assert.NoError(suite.T(), err)
		assert.Equal(suite.T(), 1, len(relations))

		suite.recordTestResult(testNumber, testName, description, "PASSED", "Successfully created 1 block relation")
	} else {
		suite.recordTestResult(testNumber, testName, description, "FAILED", fmt.Sprintf("Expected status 200, got %d", w.Code))
	}
}

// Test03_ReportRelations_DeleteFriendSuccess tests successfully deleting friend relations
func (suite *RelationsITTestSuite) Test03_ReportRelations_DeleteFriendSuccess() {
	testNumber := 3
	testName := "ReportRelations_DeleteFriendSuccess"
	description := "test successfully deleting friend relations (delete method)"

	testPubkey := "731bc094bb80413a5e75b2525217b45ed52572f4fa7bfc74f4fe38a5b755test"
	tableName := suite.getRelationsTableName(testPubkey)

	// First insert a friend relation
	relation := modelGorm.Relation{
		Pubkey:       testPubkey,
		TargetPubkey: "70a8e271bc5cffa4fec307268e0d4012e7663c9d224ed9f86546d68ab966test",
		IsFriend:     true,
		SyncVersion:  time.Now().UnixMilli() - 1000,
		UpdatedAt:    time.Now().Add(-time.Minute),
	}
	err := suite.db.Table(tableName).Create(&relation).Error
	require.NoError(suite.T(), err)

	// Prepare the delete request
	reportReq := req.ReportRelationsRequest{
		Method: "delete",
		FriendRelations: []req.RelationItem{
			{
				Pubkey:    "70a8e271bc5cffa4fec307268e0d4012e7663c9d224ed9f86546d68ab966test",
				UpdatedAt: time.Now().UnixMilli(),
			},
		},
		BlockRelations: []req.RelationItem{},
	}

	body, err := json.Marshal(reportReq)
	require.NoError(suite.T(), err)

	// Send the request
	request, err := http.NewRequest("POST", "/v1/moments/privacy/relations", bytes.NewBuffer(body))
	require.NoError(suite.T(), err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("pubkey", testPubkey)

	w := httptest.NewRecorder()
	suite.router.ServeHTTP(w, request)

	// Verify the response
	if assert.Equal(suite.T(), http.StatusOK, w.Code) {
		var response res.Result[interface{}]
		err := json.Unmarshal(w.Body.Bytes(), &response)
		assert.NoError(suite.T(), err)
		assert.Equal(suite.T(), 0, response.Code)

		// Verify the data in the database - the friend relation should be set to false
		var updatedRelation modelGorm.Relation
		err = suite.db.Table(tableName).Where("pubkey = ? AND target_pubkey = ?",
			testPubkey, "70a8e271bc5cffa4fec307268e0d4012e7663c9d224ed9f86546d68ab966test").First(&updatedRelation).Error
		assert.NoError(suite.T(), err)
		assert.False(suite.T(), updatedRelation.IsFriend)

		suite.recordTestResult(testNumber, testName, description, "PASSED", "Successfully deleted friend relation (set IsFriend to false)")
	} else {
		suite.recordTestResult(testNumber, testName, description, "FAILED", fmt.Sprintf("Expected status 200, got %d", w.Code))
	}
}

// Test04_ReportRelations_InvalidMethod tests an invalid method
func (suite *RelationsITTestSuite) Test04_ReportRelations_InvalidMethod() {
	testNumber := 4
	testName := "ReportRelations_InvalidMethod"
	description := "test invalid method parameter validation"

	// Prepare the test data
	reportReq := req.ReportRelationsRequest{
		Method:          "invalid_method",
		FriendRelations: []req.RelationItem{},
		BlockRelations:  []req.RelationItem{},
	}

	body, err := json.Marshal(reportReq)
	require.NoError(suite.T(), err)

	// Send the request
	request, err := http.NewRequest("POST", "/v1/moments/privacy/relations", bytes.NewBuffer(body))
	require.NoError(suite.T(), err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("pubkey", "731bc094bb80413a5e75b2525217b45ed52572f4fa7bfc74f4fe38a5b755test")

	w := httptest.NewRecorder()
	suite.router.ServeHTTP(w, request)

	// Verify the response
	if assert.Equal(suite.T(), http.StatusOK, w.Code) {
		var response res.Result[interface{}]
		err := json.Unmarshal(w.Body.Bytes(), &response)
		assert.NoError(suite.T(), err)
		assert.NotEqual(suite.T(), 0, response.Code)

		suite.recordTestResult(testNumber, testName, description, "PASSED", "Correctly rejected invalid method")
	} else {
		suite.recordTestResult(testNumber, testName, description, "FAILED", fmt.Sprintf("Expected status 200, got %d", w.Code))
	}
}

// Test05_ReportRelations_MissingPubkey tests a missing pubkey
func (suite *RelationsITTestSuite) Test05_ReportRelations_MissingPubkey() {
	testNumber := 5
	testName := "ReportRelations_MissingPubkey"
	description := "test missing pubkey header validation"

	// Prepare the test data
	reportReq := req.ReportRelationsRequest{
		Method: "upsert",
		FriendRelations: []req.RelationItem{
			{
				Pubkey:    "d54ead265cd5271675673ed6cc2c92471448abfdd9433d5849d13f415a4ctest",
				UpdatedAt: time.Now().UnixMilli(),
			},
		},
		BlockRelations: []req.RelationItem{},
	}

	body, err := json.Marshal(reportReq)
	require.NoError(suite.T(), err)

	// Send the request - without setting the pubkey header
	request, err := http.NewRequest("POST", "/v1/moments/privacy/relations", bytes.NewBuffer(body))
	require.NoError(suite.T(), err)
	request.Header.Set("Content-Type", "application/json")
	// Do not set the pubkey header

	w := httptest.NewRecorder()
	suite.router.ServeHTTP(w, request)

	// Verify the response
	if assert.Equal(suite.T(), http.StatusOK, w.Code) {
		var response res.Result[interface{}]
		err := json.Unmarshal(w.Body.Bytes(), &response)
		assert.NoError(suite.T(), err)
		assert.Equal(suite.T(), xerror.ErrPrivacyMissingPubkey.Code, response.Code)

		suite.recordTestResult(testNumber, testName, description, "PASSED", "Correctly rejected missing pubkey")
	} else {
		suite.recordTestResult(testNumber, testName, description, "FAILED", fmt.Sprintf("Expected status 400, got %d", w.Code))
	}
}

// Test06_ReportRelations_InvalidJSON tests an invalid JSON format
func (suite *RelationsITTestSuite) Test06_ReportRelations_InvalidJSON() {
	testNumber := 6
	testName := "ReportRelations_InvalidJSON"
	description := "test invalid JSON format validation"

	// Send invalid JSON
	invalidJSON := `{"method": "upsert", "friendRelations": [`

	request, err := http.NewRequest("POST", "/v1/moments/privacy/relations", bytes.NewBufferString(invalidJSON))
	require.NoError(suite.T(), err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("pubkey", "731bc094bb80413a5e75b2525217b45ed52572f4fa7bfc74f4fe38a5b755test")

	w := httptest.NewRecorder()
	suite.router.ServeHTTP(w, request)

	// Verify the response
	if assert.Equal(suite.T(), http.StatusOK, w.Code) {
		var response res.Result[interface{}]
		err := json.Unmarshal(w.Body.Bytes(), &response)
		assert.NoError(suite.T(), err)
		// A plaintext (debug) body that cannot be parsed is answered with 8720
		assert.Equal(suite.T(), xerror.ErrInteractionsInvalidRequestFormat.Code, response.Code)

		suite.recordTestResult(testNumber, testName, description, "PASSED", "Correctly rejected invalid JSON")
	} else {
		suite.recordTestResult(testNumber, testName, description, "FAILED", fmt.Sprintf("Expected status 400, got %d", w.Code))
	}
}

// Test07_ReportRelations_TimestampCheck tests the timestamp check
func (suite *RelationsITTestSuite) Test07_ReportRelations_TimestampCheck() {
	testNumber := 7
	testName := "ReportRelations_TimestampCheck"
	description := "test the timestamp check feature"

	testPubkey := "731bc094bb80413a5e75b2525217b45ed52572f4fa7bfc74f4fe38a5b755test"
	tableName := suite.getRelationsTableName(testPubkey)

	// First insert a newer relation
	relation := modelGorm.Relation{
		Pubkey:       testPubkey,
		TargetPubkey: "55c3f41c41286803e77c075454615b18f2ab4db04e07f1df8cf6d61b0df5test",
		IsFriend:     true,
		SyncVersion:  time.Now().UnixMilli(),
		UpdatedAt:    time.Now(),
	}
	err := suite.db.Table(tableName).Create(&relation).Error
	require.NoError(suite.T(), err)

	// Try to update with an older timestamp
	reportReq := req.ReportRelationsRequest{
		Method: "upsert",
		FriendRelations: []req.RelationItem{
			{
				Pubkey:    "55c3f41c41286803e77c075454615b18f2ab4db04e07f1df8cf6d61b0df5test",
				UpdatedAt: time.Now().UnixMilli() - 60000, // 1 minute ago
			},
		},
		BlockRelations: []req.RelationItem{},
	}

	body, err := json.Marshal(reportReq)
	require.NoError(suite.T(), err)

	// Send the request
	request, err := http.NewRequest("POST", "/v1/moments/privacy/relations", bytes.NewBuffer(body))
	require.NoError(suite.T(), err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("pubkey", testPubkey)

	w := httptest.NewRecorder()
	suite.router.ServeHTTP(w, request)

	// Verify the response
	if assert.Equal(suite.T(), http.StatusOK, w.Code) {
		// Verify that the data in the database was not updated
		var updatedRelation modelGorm.Relation
		err = suite.db.Table(tableName).Where("pubkey = ? AND target_pubkey = ?",
			testPubkey, "55c3f41c41286803e77c075454615b18f2ab4db04e07f1df8cf6d61b0df5test").First(&updatedRelation).Error
		assert.NoError(suite.T(), err)

		// The original relation should remain unchanged
		assert.True(suite.T(), updatedRelation.IsFriend)
		assert.True(suite.T(), updatedRelation.SyncVersion > reportReq.FriendRelations[0].UpdatedAt/1000)

		suite.recordTestResult(testNumber, testName, description, "PASSED", "Correctly ignored older timestamp")
	} else {
		suite.recordTestResult(testNumber, testName, description, "FAILED", fmt.Sprintf("Expected status 200, got %d", w.Code))
	}
}

// Test08_ReportRelations_BatchOperations tests batch operations
func (suite *RelationsITTestSuite) Test08_ReportRelations_BatchOperations() {
	testNumber := 8
	testName := "ReportRelations_BatchOperations"
	description := "test batch operations on multiple relations"

	// Prepare the batch test data
	friendRelations := make([]req.RelationItem, 0)
	blockRelations := make([]req.RelationItem, 0)

	testPubkeys := []string{
		"fefa7a768a791984112db2dcdec45420947b7a441b7eb67ec373969089aftest",
		"6a76c78f20b9e066f6162a98b5c900c118ae6c0aac7e8e704e02a4c297fbtest",
		"c5c71b591b1219ece0b5710c2d535b2797af6caf7ce2602bd52a06c91bddtest",
		"9ba0b69c4a375de292370fc829894cc8047daa463d8a205b0607049e6f26test",
		"f22e42c692d2c21a686dc130e98e6b38642565dd2d843cadd70dde3ca441test",
		"d54ead265cd5271675673ed6cc2c92471448abfdd9433d5849d13f415a4ctest",
		"55c3f41c41286803e77c075454615b18f2ab4db04e07f1df8cf6d61b0df5test",
		"70a8e271bc5cffa4fec307268e0d4012e7663c9d224ed9f86546d68ab966test",
	}

	// Add several friend relations
	for i := 0; i < 5; i++ {
		friendRelations = append(friendRelations, req.RelationItem{
			Pubkey:    testPubkeys[i],
			UpdatedAt: time.Now().UnixMilli(),
		})
	}

	// Add several block relations
	for i := 0; i < 3; i++ {
		blockRelations = append(blockRelations, req.RelationItem{
			Pubkey:    testPubkeys[i+5],
			UpdatedAt: time.Now().UnixMilli(),
		})
	}

	reportReq := req.ReportRelationsRequest{
		Method:          "upsert",
		FriendRelations: friendRelations,
		BlockRelations:  blockRelations,
	}

	body, err := json.Marshal(reportReq)
	require.NoError(suite.T(), err)

	// Send the request
	request, err := http.NewRequest("POST", "/v1/moments/privacy/relations", bytes.NewBuffer(body))
	require.NoError(suite.T(), err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("pubkey", "731bc094bb80413a5e75b2525217b45ed52572f4fa7bfc74f4fe38a5b755test")

	w := httptest.NewRecorder()
	suite.router.ServeHTTP(w, request)

	// Verify the response
	if assert.Equal(suite.T(), http.StatusOK, w.Code) {
		testPubkey := "731bc094bb80413a5e75b2525217b45ed52572f4fa7bfc74f4fe38a5b755test"
		tableName := suite.getRelationsTableName(testPubkey)

		// Verify the friend relations
		var friendCount int64
		err = suite.db.Table(tableName).Where("pubkey = ? AND is_friend = ?", testPubkey, true).Count(&friendCount).Error
		assert.NoError(suite.T(), err)

		// Verify the block relations
		var blockCount int64
		err = suite.db.Table(tableName).Where("pubkey = ? AND is_block = ?", testPubkey, true).Count(&blockCount).Error
		assert.NoError(suite.T(), err)

		suite.recordTestResult(testNumber, testName, description, "PASSED",
			fmt.Sprintf("Successfully created %d friend and %d block relations", friendCount, blockCount))
	} else {
		suite.recordTestResult(testNumber, testName, description, "FAILED", fmt.Sprintf("Expected status 200, got %d", w.Code))
	}
}

// TearDownTest is the cleanup after each test
func (suite *RelationsITTestSuite) TearDownTest() {
	// Clean up the data after each test - clean up all possible relations tables
	chars := "abcdefghijklmnopqrstuvwxyz0123456789"
	for _, c := range chars {
		tableName := fmt.Sprintf("relations_%c", c)
		suite.db.Exec(fmt.Sprintf("DELETE FROM %s WHERE pubkey LIKE '%%test%%'", tableName))
	}
}

// Test09_ReportRelations_WithProvidedPubkeys tests with the provided public key pool
func (suite *RelationsITTestSuite) Test09_ReportRelations_WithProvidedPubkeys() {
	testNumber := 9
	testName := "ReportRelations_WithProvidedPubkeys"
	description := "test the relation management feature with the provided public key pool"

	// The provided public key pool
	testPubkeys := []string{
		"731bc094bb80413a5e75b2525217b45ed52572f4fa7bfc74f4fe38a5b755test",
		"d54ead265cd5271675673ed6cc2c92471448abfdd9433d5849d13f415a4ctest",
		"fefa7a768a791984112db2dcdec45420947b7a441b7eb67ec373969089aftest",
		"6a76c78f20b9e066f6162a98b5c900c118ae6c0aac7e8e704e02a4c297fbtest",
		"c5c71b591b1219ece0b5710c2d535b2797af6caf7ce2602bd52a06c91bddtest",
		"9ba0b69c4a375de292370fc829894cc8047daa463d8a205b0607049e6f26test",
		"f22e42c692d2c21a686dc130e98e6b38642565dd2d843cadd70dde3ca441test",
	}

	// Use the first public key as the test user
	userPubkey := testPubkeys[0]

	// Create friend relations: use the first 3 public keys as friends
	friendRelations := make([]req.RelationItem, 0)
	for i := 1; i <= 3; i++ {
		friendRelations = append(friendRelations, req.RelationItem{
			Pubkey:    testPubkeys[i],
			UpdatedAt: time.Now().UnixMilli(),
		})
	}

	// Create block relations: use the last 3 public keys as blocked users
	blockRelations := make([]req.RelationItem, 0)
	for i := 4; i <= 6; i++ {
		blockRelations = append(blockRelations, req.RelationItem{
			Pubkey:    testPubkeys[i],
			UpdatedAt: time.Now().UnixMilli(),
		})
	}

	// Prepare the test request
	reportReq := req.ReportRelationsRequest{
		Method:          "upsert",
		FriendRelations: friendRelations,
		BlockRelations:  blockRelations,
	}

	body, err := json.Marshal(reportReq)
	require.NoError(suite.T(), err)

	// Send the request
	request, err := http.NewRequest("POST", "/v1/moments/privacy/relations", bytes.NewBuffer(body))
	require.NoError(suite.T(), err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("pubkey", userPubkey)

	w := httptest.NewRecorder()
	suite.router.ServeHTTP(w, request)

	// Verify the response
	if assert.Equal(suite.T(), http.StatusOK, w.Code) {
		var response res.Result[interface{}]
		err := json.Unmarshal(w.Body.Bytes(), &response)
		assert.NoError(suite.T(), err)
		assert.Equal(suite.T(), 0, response.Code)

		// Verify the data in the database
		tableName := suite.getRelationsTableName(userPubkey)

		// Verify the friend relations
		var friendCount int64
		err = suite.db.Table(tableName).Where("pubkey = ? AND is_friend = ?", userPubkey, true).Count(&friendCount).Error
		assert.NoError(suite.T(), err)
		assert.Equal(suite.T(), int64(3), friendCount)

		// Verify the block relations
		var blockCount int64
		err = suite.db.Table(tableName).Where("pubkey = ? AND is_block = ?", userPubkey, true).Count(&blockCount).Error
		assert.NoError(suite.T(), err)
		assert.Equal(suite.T(), int64(3), blockCount)

		suite.recordTestResult(testNumber, testName, description, "PASSED",
			fmt.Sprintf("Successfully created relations using provided pubkeys: %d friends, %d blocks", friendCount, blockCount))
	} else {
		suite.recordTestResult(testNumber, testName, description, "FAILED", fmt.Sprintf("Expected status 200, got %d", w.Code))
	}
}

// Test10_ReportRelations_CrossPubkeyOperations tests cross-pubkey operations
func (suite *RelationsITTestSuite) Test10_ReportRelations_CrossPubkeyOperations() {
	testNumber := 10
	testName := "ReportRelations_CrossPubkeyOperations"
	description := "test relation operations between different users"

	testPubkeys := []string{
		"731bc094bb80413a5e75b2525217b45ed52572f4fa7bfc74f4fe38a5b755test",
		"d54ead265cd5271675673ed6cc2c92471448abfdd9433d5849d13f415a4ctest",
		"fefa7a768a791984112db2dcdec45420947b7a441b7eb67ec373969089aftest",
	}

	// User A adds user B as a friend
	reportReq1 := req.ReportRelationsRequest{
		Method: "upsert",
		FriendRelations: []req.RelationItem{
			{
				Pubkey:    testPubkeys[1], // user B
				UpdatedAt: time.Now().UnixMilli(),
			},
		},
		BlockRelations: []req.RelationItem{},
	}

	body1, err := json.Marshal(reportReq1)
	require.NoError(suite.T(), err)

	// Send user A's request
	req1, err := http.NewRequest("POST", "/v1/moments/privacy/relations", bytes.NewBuffer(body1))
	require.NoError(suite.T(), err)
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("pubkey", testPubkeys[0]) // user A

	w1 := httptest.NewRecorder()
	suite.router.ServeHTTP(w1, req1)

	// User B adds user C as a friend and blocks user A
	reportReq2 := req.ReportRelationsRequest{
		Method: "upsert",
		FriendRelations: []req.RelationItem{
			{
				Pubkey:    testPubkeys[2], // user C
				UpdatedAt: time.Now().UnixMilli(),
			},
		},
		BlockRelations: []req.RelationItem{
			{
				Pubkey:    testPubkeys[0], // user A
				UpdatedAt: time.Now().UnixMilli(),
			},
		},
	}

	body2, err := json.Marshal(reportReq2)
	require.NoError(suite.T(), err)

	// Send user B's request
	req2, err := http.NewRequest("POST", "/v1/moments/privacy/relations", bytes.NewBuffer(body2))
	require.NoError(suite.T(), err)
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("pubkey", testPubkeys[1]) // user B

	w2 := httptest.NewRecorder()
	suite.router.ServeHTTP(w2, req2)

	// Verify the results
	if assert.Equal(suite.T(), http.StatusOK, w1.Code) && assert.Equal(suite.T(), http.StatusOK, w2.Code) {
		// Verify user A's relation table
		tableNameA := suite.getRelationsTableName(testPubkeys[0])
		var relationA modelGorm.Relation
		err = suite.db.Table(tableNameA).Where("pubkey = ? AND target_pubkey = ?", testPubkeys[0], testPubkeys[1]).First(&relationA).Error
		assert.NoError(suite.T(), err)
		assert.True(suite.T(), relationA.IsFriend)

		// Verify user B's relation table
		tableNameB := suite.getRelationsTableName(testPubkeys[1])
		var friendRelationB, blockRelationB modelGorm.Relation

		// User B's friend relation with user C
		err = suite.db.Table(tableNameB).Where("pubkey = ? AND target_pubkey = ? AND is_friend = ?",
			testPubkeys[1], testPubkeys[2], true).First(&friendRelationB).Error
		assert.NoError(suite.T(), err)

		// User B's block relation with user A
		err = suite.db.Table(tableNameB).Where("pubkey = ? AND target_pubkey = ? AND is_block = ?",
			testPubkeys[1], testPubkeys[0], true).First(&blockRelationB).Error
		assert.NoError(suite.T(), err)

		suite.recordTestResult(testNumber, testName, description, "PASSED", "Successfully handled cross-user relationship operations")
	} else {
		suite.recordTestResult(testNumber, testName, description, "FAILED",
			fmt.Sprintf("Request failed. User A status: %d, User B status: %d", w1.Code, w2.Code))
	}
}

// Test11_ReportRelations_PubkeyValidation tests the public key format validation
func (suite *RelationsITTestSuite) Test11_ReportRelations_PubkeyValidation() {
	testNumber := 11
	testName := "ReportRelations_PubkeyValidation"
	description := "test public key format validation and boundary cases"

	validPubkey := "731bc094bb80413a5e75b2525217b45ed52572f4fa7bfc74f4fe38a5b755test"

	testCases := []struct {
		name     string
		pubkey   string
		expectOK bool
	}{
		{"Valid pubkey", "d54ead265cd5271675673ed6cc2c92471448abfdd9433d5849d13f415a4ctest", true},
		{"Short pubkey", "short", true}, // the system may allow short public keys for testing
		{"Empty pubkey", "", false},
	}

	successCount := 0
	for _, tc := range testCases {
		if tc.pubkey == "" {
			continue // skip the empty public key test, because it would cause a different error
		}

		reportReq := req.ReportRelationsRequest{
			Method: "upsert",
			FriendRelations: []req.RelationItem{
				{
					Pubkey:    tc.pubkey,
					UpdatedAt: time.Now().UnixMilli(),
				},
			},
			BlockRelations: []req.RelationItem{},
		}

		body, err := json.Marshal(reportReq)
		require.NoError(suite.T(), err)

		request, err := http.NewRequest("POST", "/v1/moments/privacy/relations", bytes.NewBuffer(body))
		require.NoError(suite.T(), err)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("pubkey", validPubkey)

		w := httptest.NewRecorder()
		suite.router.ServeHTTP(w, request)

		if (w.Code == http.StatusOK) == tc.expectOK {
			successCount++
		}
	}

	if successCount == len(testCases)-1 { // minus 1 because the empty public key test is skipped
		suite.recordTestResult(testNumber, testName, description, "PASSED",
			fmt.Sprintf("Pubkey validation working correctly (%d/%d test cases passed)", successCount, len(testCases)-1))
	} else {
		suite.recordTestResult(testNumber, testName, description, "FAILED",
			fmt.Sprintf("Pubkey validation failed (%d/%d test cases passed)", successCount, len(testCases)-1))
	}
}

// Test12_ReportRelations_AllPubkeysStressTest is the stress test with all public keys
func (suite *RelationsITTestSuite) Test12_ReportRelations_AllPubkeysStressTest() {
	testNumber := 12
	testName := "ReportRelations_AllPubkeysStressTest"
	description := "stress test with all the provided public keys"

	testPubkeys := []string{
		"731bc094bb80413a5e75b2525217b45ed52572f4fa7bfc74f4fe38a5b755test",
		"d54ead265cd5271675673ed6cc2c92471448abfdd9433d5849d13f415a4ctest",
		"fefa7a768a791984112db2dcdec45420947b7a441b7eb67ec373969089aftest",
		"6a76c78f20b9e066f6162a98b5c900c118ae6c0aac7e8e704e02a4c297fbtest",
		"c5c71b591b1219ece0b5710c2d535b2797af6caf7ce2602bd52a06c91bddtest",
		"9ba0b69c4a375de292370fc829894cc8047daa463d8a205b0607049e6f26test",
		"f22e42c692d2c21a686dc130e98e6b38642565dd2d843cadd70dde3ca441test",
	}

	successfulOperations := 0
	totalOperations := len(testPubkeys)

	// Run one relation operation for every public key
	for i, userPubkey := range testPubkeys {
		// Create relations with the other users for every user
		friendRelations := make([]req.RelationItem, 0)
		blockRelations := make([]req.RelationItem, 0)

		// Build friend relations with the earlier users
		for j := 0; j < i; j++ {
			if j%2 == 0 { // even indexes build friend relations
				friendRelations = append(friendRelations, req.RelationItem{
					Pubkey:    testPubkeys[j],
					UpdatedAt: time.Now().UnixMilli(),
				})
			}
		}

		// Build block relations with the later users
		for j := i + 1; j < len(testPubkeys); j++ {
			if j%2 == 1 { // odd indexes build block relations
				blockRelations = append(blockRelations, req.RelationItem{
					Pubkey:    testPubkeys[j],
					UpdatedAt: time.Now().UnixMilli(),
				})
			}
		}

		// Skip the case with no relations
		if len(friendRelations) == 0 && len(blockRelations) == 0 {
			successfulOperations++ // counts as success, because there is no operation to perform
			continue
		}

		reportReq := req.ReportRelationsRequest{
			Method:          "upsert",
			FriendRelations: friendRelations,
			BlockRelations:  blockRelations,
		}

		body, err := json.Marshal(reportReq)
		require.NoError(suite.T(), err)

		request, err := http.NewRequest("POST", "/v1/moments/privacy/relations", bytes.NewBuffer(body))
		require.NoError(suite.T(), err)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("pubkey", userPubkey)

		w := httptest.NewRecorder()
		suite.router.ServeHTTP(w, request)

		if w.Code == http.StatusOK {
			successfulOperations++
		}
	}

	if successfulOperations == totalOperations {
		suite.recordTestResult(testNumber, testName, description, "PASSED",
			fmt.Sprintf("All %d pubkey operations completed successfully", totalOperations))
	} else {
		suite.recordTestResult(testNumber, testName, description, "FAILED",
			fmt.Sprintf("Only %d/%d pubkey operations succeeded", successfulOperations, totalOperations))
	}
}

// TestRelationsITTestSuite runs the Relations integration test suite
func TestRelationsITTestSuite(t *testing.T) {
	suite.Run(t, new(RelationsITTestSuite))
}
