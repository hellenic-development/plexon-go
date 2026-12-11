// Package plexon is a client for the Plexon API (https://plexon.ai/api/),
// the pay as you go API a company uses to serve its own customers with
// Plexon's models.
//
// A company holds one company key on its server. Each of its customers is an
// account, named by a handle, the company's own id for that person:
//
//	client := plexon.New(os.Getenv("PLEXON_COMPANY_KEY"))
//	acct := client.Account("cust-4821")
//
//	resp, err := acct.Chat(ctx, plexon.ChatRequest{
//		Messages: []plexon.Message{plexon.UserText("Hi")},
//	})
//
// The model routes hang off [Account]: [Account.Chat] and
// [Account.ChatStream], [Account.Image], [Account.Video], [Account.Music],
// [Account.Speak], [Account.Transcribe], [Account.HostedTools] and
// [Account.Balance]. The company's money routes hang off [Client]:
// [Client.Company], [Client.TopUpPool], [Client.CreateAccount],
// [Client.TopUpAccount] and the histories. So do your company's knowledge
// stores, documents Plexon keeps for you and the model searches with
// [Account.KnowledgeSearch] and [Account.KnowledgeRead]: start at
// [Client.KnowledgeStores]. Or set [ChatRequest.Knowledge] and a chat call
// searches them itself and hands the passages to the model with the question.
//
// Desktop access lets your people use the Plexon desktop app from your pool,
// inside monthly amounts: [Client.DesktopAccess] reads it,
// [Client.SetDesktopAccess] changes the switch, the share and your company's
// own amount, [Client.SetGroupAmount] and [Client.ClearGroupAmount] set a
// group's amount, and [Client.DesktopMembers] lists what each person may
// still draw. The amounts bind a person's own use only, never a call your
// software makes with the company key: [Error.CompanyLimit] says which one
// stopped a call.
//
// A chat turn can reach the web two ways. Set [ChatRequest.WebTools] and the
// model searches or reads links within one chat call; read
// [ChatResponse.Sources], [ChatResponse.Citations] and [ChatResponse.Web] on
// the answer. To read the text of a scanned PDF, an Office file or a picture,
// call [Account.OCR]. Or offer the hosted tools plexon_web_search and plexon_read_url
// from [Account.HostedTools] in [ChatRequest.Tools], beside tools of your
// own, and forward each call the model makes with [Account.RunToolCall]. That
// takes more chat calls, and each search that returns results and each page
// a read returns is charged. The other hosted tools are charged too: the food
// lookup, Medical Reference and the knowledge tools for each call they
// served, plexon_ocr for each page it read.
//
// A chat turn can also answer as a JSON document that follows a schema: set
// [ChatRequest.ResponseFormat] with [JSONSchema]. By default the library
// sends the schema as one more tool, [AnswerToolName], and reads the call's
// arguments back as the reply's text ([Delivery] says where and how to
// choose). The server does not check the answer; the library does, tries
// two free mends on a miss ([ChatResponse.Mends]), and hands back a
// [*SchemaError] beside the response when it still does not match. It sends
// a repair call, charged like the first, only when
// [ChatRequest.MaxRepairCalls] asks for one. [ChatResponse.Decode] reads the
// document into your type.
//
// Three rules of the API shape the library. The server keeps no conversation,
// so every chat call sends all of it ([Conversation] holds one). A paid model
// call takes no idempotency key, so the library never retries a failed call:
// see [Error.Retryable]. And a call that has started is finished and charged even
// when you stop listening: see [ErrStreamCut].
//
// Every failure the server reports is an [*Error]. Branch on its Key with
// errors.Is, never on the status or the message.
package plexon
