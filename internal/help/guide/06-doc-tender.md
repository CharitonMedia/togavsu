# Doc Tender

## Doc Tender {#doc-tender}
<!-- template: doctender/review.html, doctender/guide.html, doctender/admin.html | path: /doc-tender/review, /doc-tender/guide, /admin/doc-tender | where: Sidebar > Documents > Doc Tender | keywords: review queue, file processing, naming, categories, category model, markdown copy, exceptions, ocr, transcript -->
Doc Tender reads every file as soon as it lands in a matter. That covers staff and client uploads, saves from the editor, importers, the drop folder, and files from modules. With the email module or a phone or Zoom module installed, filed mail and recordings come in the same way.

It reads nothing while an admin has **Doc Tender on** switched off under Administrative > Doc Tender. Files already in Togavsu when Doc Tender is installed are listed and left alone; each one runs when someone presses **Process with Doc Tender** on it. A file on a closed matter shows **Not processed (matter closed)** and costs nothing until the matter reopens. Until the AI tab has a provider key, or a local model's address with local picked as the primary provider, files are stored and listed while their jobs wait. The firm picks the model for each step, and a local model can do any of them.

### How each file type is read
- Text files, Markdown and HTML included, are read as they are.
- Word-type documents (DOCX, DOC, ODT, RTF) are converted. The document's own word and page counts are noted beside it.
- Spreadsheets (XLSX, XLS and CSV) become one table per sheet.
- PDFs are read one page at a time. A page with a usable text layer is kept as it is. A scanned page goes to the OCR model on the AI tab. On its last try it goes to Tesseract, then to the second vision model. A damaged PDF gets a repair pass before it's called damaged. A failed page is retried by itself, so a long PDF never starts over at page 1.
- Photos are read and described, and keep their own date, camera and place. Once a matter goes 10 minutes with no new photos (the default), photos of one multi-page document are combined into one PDF, a photo to a page, and the photos stay linked to it as its sources. If grouping keeps failing, each photo is filed on its own.
- Audio gets a transcript with timestamps, checked for gaps. Video is read in 2-minute stretches and written up as an overview, a timeline, the key moments and any gaps. The transcript and the write-up are saved as PDFs next to the recording.
- Anything else is flagged as unsupported and stays in the matter.

Every file it reads gets a Markdown copy saved next to the original, with the same name and the .md extension. Search and modules read that copy. A reprocess adds a new copy and keeps the old one. The copies are deleted only when an admin empties the file from the trash.

Doc Tender labels each file with what it is, its date, and a summary. The label also pulls the key names, dates, amounts, and case numbers, each tied to its page or timestamp. Each file gets one category. The file stays in the folder it arrived in, and the category is recorded on it. Choosing a category sets no deadline and sends nothing.

### How a category is picked
Two rules come first. A Zoom recording is a call or meeting. An email from one of the firm's court email domains is a court notice. The list starts empty; an admin adds domains, such as courts.mo.gov for Missouri state courts, under Administrative > Doc Tender. For other files, the **Categorizing model** on the AI tab picks a category. If your firm configures an optional category service, it gets the file's name and up to 6,000 characters first. Its pick stands if it meets **Category model confidence** (0.955 by default) and matches a firm category. If it can't decide or the service is down, the AI tab's categorizing model decides. If it slips, see [Retraining the category model](/help/topics/doc-tender-category-model).

### Document types are your firm's own list
A document type is separate from the category, and Doc Tender never sets it. An admin adds the firm's types on the Doc Tender settings page, one to a line, and retires the ones it stops using. Staff pick a type under **Document type** on a file's page. The page shows what Doc Tender read from the document separately, under **Doc Tender output**.

### Doc Tender names a file once
Names come from the naming pattern. The default is client last name, matter number, what the file is, and the document's own date, in lowercase with hyphens: smith-2026-0042-motion-to-withdraw-2026-10-15.docx. A document with no date gets no date in its name. If the matter already has that name, Doc Tender adds -2, then -3. Status never goes in a name.

Once a person sets a file's name, category, matter, or photo grouping, that value is locked against Doc Tender.

### Only exceptions reach the review queue
A file goes to the queue when:
- Doc Tender can't match it to a matter, or it looks like it belongs to a different one.
- Its label, category or reading still failed after its retries.
- The file is password-protected or damaged.
- The file is a type Doc Tender can't read.
- The file holds text written to give orders to an AI model. Doc Tender leaves the file's name and folder alone and emails the admins right away.
- The AI provider has been down for an hour (the default).

A label or category Doc Tender settles goes straight onto the file. Attorneys, staff and admins see the queue. The Doc Tender entry in the sidebar shows a live count of the open items you can see. A file with an open item shows **Needs attention** in file lists and on its own page, and you can still open it and download it. Anyone at the firm can press **Process with Doc Tender** or **Re-run** on the file's page.

One email at 7:00 a.m. firm time lists every file that needs attention, every day until each one clears. No email goes out on a day with nothing open. If the 7:00 a.m. run hasn't finished, or its email has failed to send, for 26 hours, admins see a banner on the home page.

To clear an item, click **Review**, pick one of these, and click **Save decision**:
- **Accept** takes the best answer.
- **Correct** lets you set the right name or category, or regroup photos.
- **Assign matter** puts the file on the matter you pick. The list shows every matter you can see, closed ones included, since a document can belong to a closed matter. It starts with as many as the API maximum page size setting allows. To find any other, type part of its number, name or client's name in the search box beside it. If search isn't working, the list turns back into a box where you can type the matter's id, the last part of its page address.
- **Retry** runs the failed step again.
- **Keep as is** leaves the file the way it is, flag and all.

Doc Tender never moves a file to another matter on its own.

### Admins set it up on two pages and the AI tab
The [Doc Tender settings](/admin/doc-tender) page (admins only) holds the naming pattern, the categories, the document types, and the training file for retraining the category model. The same page shows AI spend, day by day, for each matter and file type.

[Administrative > Doc Tender](/admin?tab=doc_tender) has the **Doc Tender on** switch and sets the category model's address and confidence, the court email domains, how long photos wait before grouping, the retry schedule, who gets the daily email, and when it goes out. Doc Tender's models are on the AI tab. A matter's files page, under Documents > Open files, shows each file's Doc Tender status.

Click **Customize** to move or hide the panels on the review queue, the guide, and the Doc Tender settings page. Each page keeps its setups; the [Matter screen](/help/topics/practice-matter) topic covers how they work.

## Doc Tender review item {#doc-tender-item}
<!-- template: doctender/item.html | path: /doc-tender/review/{exception_id} | where: Sidebar > Documents > Doc Tender > Review | keywords: accept, correct, assign matter, retry, keep as is, best answer, prompt injection -->
One item from the review queue. It shows the file and what's wrong, plus any other flags on it. Doc Tender's best answer is below. To clear it:
1. Pick **Accept**, **Correct**, **Assign matter**, **Retry**, or **Keep as is**.
2. Add a note if you want one.
3. Click **Save decision**.

The file stays downloadable the whole time. If a file holds text written to give orders to an AI model, that text is quoted on this page only. Nothing in it is followed. Click **Customize** to move or hide this page's panels; the Decide form works the same wherever it sits. See [Doc Tender](/help/topics/doc-tender) for what each problem means.

## Retraining the category model {#doc-tender-category-model}
<!-- path: /admin/doc-tender | where: Administrative > Doc Tender > Categories | keywords: category model, laya, retrain, training file, training set, ai agent, prompt, graphics card, gpu, report, roll back -->
Laya is optional and off by default. For ordinary use, leave Category model address empty on the Doc Tender admin tab and select Categorizing model on the AI tab. The runtime has no trained weights. To opt in, follow **Enable the optional Laya runtime** in the [install guide](https://github.com/CharitonMedia/togavsu/blob/main/docs/release/INSTALL.md#enable-the-optional-laya-runtime) to mount an authorized model, verify it loaded, and set the address. The category model picks a category from the firm's list and says how sure it is. It writes nothing. Retrain it when it slips: staff keep fixing categories by hand, or the same kind of document lands in the wrong place week after week. Each category a person set counts three times in training.

You need admin access, a terminal on the computer that runs Togavsu, opened in the Togavsu folder (the one with compose.yaml), and at least 50 categorized documents. The trainer stops if it has fewer. It knows the categories Togavsu ships with; documents in a category your firm added are skipped, and the categorizing model on the AI tab keeps deciding those.

### 1. Download the training file
On the [Doc Tender settings page](/admin/doc-tender), under Categories, choose **Download training file**. Save it as category-training.jsonl in the laya-models folder inside the Togavsu folder. It holds the text of every categorized document you can open. Keep it on firm equipment and delete it once you're done.

### Let your AI agent pick the training set
Between steps 1 and 2, you can hand the training file to your AI agent and have it choose what goes in. Use an agent that runs where your firm lets client files go; the file holds the text of real documents. Paste the prompt below into the agent along with the file. Save the file it gives back as category-training.jsonl in the laya-models folder, in place of the download, and go on to step 2.

A good set looks like this:
- **At least 30 documents in each category you care about.** A category with fewer than 4 is trained on but never tested, so the report can't tell you how the new model does with it.
- **Rough balance.** If one category has 900 documents and another has 40, the model learns to guess the big one. Trim the big categories until none has more than 10 times the smallest, and keep a spread of matters, years, and file types in what's left.
- **Correct labels only.** A document filed under the wrong category teaches the wrong answer. Leave it out, then fix its category in Togavsu so the next download is right. Lines marked "corrected": true were picked by a person; keep them.
- **No piles of the same form.** Forty copies of one intake sheet teach the model one document.

When a category is thin, find more real examples: open files of that kind in Togavsu, set their category by hand, and download the file again. Don't have the agent write made-up documents to pad a category. The model would learn how the agent writes, and your firm's mail doesn't read like that.

After training, read the ten most common mix-ups in report.json. Two categories that keep trading documents need more clear examples of each. Add them and train again into a new folder.

```
I'm retraining the category model in our Togavsu install. The attached file,
category-training.jsonl, has one JSON object per line: file_id, name, text,
category, and corrected (true when a person chose the category).

Make a new file in the same format, keeping only the lines that pass these rules:

1. Keep only these categories: court_filing, court_notice, discovery,
   correspondence, agency_notice, estate_planning, property_title,
   financial_record, personal_record, medical_insurance, police_criminal,
   call_meeting, evidence_media, engagement_intake, firm_work_product,
   reference, contracts_agreements. The trainer skips every other category.
2. Keep every line marked "corrected": true unless its text is blank or garbled.
3. Read the name and text of every other line. If the document plainly belongs
   in a different category, drop it and list it for me with the category you
   would give it. Never change a category yourself.
4. Where the same form or letter appears many times with only names or dates
   changed, keep the two clearest copies.
5. Drop lines whose text is mostly blank, garbled, or scanner noise.
6. No category may have more than 10 times as many lines as the smallest one
   you kept. Trim the largest categories, keeping a spread of names, dates,
   and document types.
7. Don't edit any name or text, and don't write new documents.

Then tell me how many lines you kept in each category, which categories have
fewer than 30, every line you dropped as miscategorized with the category you
suggest and its file_id, and how many you dropped for each other rule.
Don't send this file or its contents anywhere else.
```

### 2. Train
On Linux, let the trainer write as you first:

`echo "TOGAVSU_LAYA_TRAIN_USER=$(id -u):$(id -g)" >> .env`

Docker Desktop on Windows and Mac skips that step. Then run this, with a new folder name after --out:

`docker compose run --rm laya-train --train /var/lib/togavsu-laya/category-training.jsonl --out /var/lib/togavsu-laya/model-2026-12`

On the processor, 100 documents took 3 minutes on a 64-core server; plan on about an hour for every 2,000, longer on a smaller machine. The trainer has no network access. It starts from the model you run now, holds back 15% of the documents to test on and leaves the running model alone. It won't write into a folder that already has files in it.

### 3. Read the report
The last line says whether the new model did better on the test documents. report.json in the new folder has the numbers for both models: how many each got right, how many each would have decided without the categorizing model, how often those picks were right, and the ten most common mix-ups. Better means it's no worse on the picks it makes alone, and it either got more right or got as many right while settling more documents itself. If it isn't better, delete the new folder and keep what you have.

### 4. Switch to the new model
Add one line to .env in the Togavsu folder, with your folder name:

`TOGAVSU_LAYA_MODEL_DIR=/var/lib/togavsu-laya/model-2026-12`

Then restart only the category model:

`docker compose up -d laya`

The next document uses it. Files already categorized keep their category. To go back, point that line at the previous authorized model folder and run `docker compose up -d laya` again; or clear Category model address in Admin to use the categorizing model instead.

### With a graphics card
The signed runtime runs on the processor. If you build from source and have an NVIDIA card (the NVIDIA Container Toolkit on Linux, or GPU support for WSL 2 in Docker Desktop on Windows), put `-f compose.yaml -f deploy/laya/compose.gpu.yaml` after `docker compose` in every command above, and build once with:

`docker compose -f compose.yaml -f deploy/laya/compose.gpu.yaml up -d --build laya`
