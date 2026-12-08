# Doc Tender

## Doc Tender {#doc-tender}
<!-- template: doctender/review.html, doctender/guide.html, doctender/admin.html | path: /doc-tender/review, /doc-tender/guide, /admin/doc-tender | where: Sidebar > Documents > Doc Tender (admins and attorneys) | keywords: review queue, file processing, naming, categories, category model, markdown copy, exceptions, ocr, transcript -->
Doc Tender processes every file that lands in a matter as it arrives: staff and client uploads, the editor, filed mail, recordings, importers, the drop folder and module files. Nothing waits for a nightly batch. A file on a closed matter is listed as Not processed (matter closed) and costs nothing until the matter reopens. Until the AI tab has a provider key, files are stored and listed and their jobs wait.

### What it does with each file type
- Text, Markdown and HTML are read as they are.
- Word and other documents (DOCX, DOC, ODT, RTF) are converted. A document that converts is kept; its own word and page counts are noted beside it.
- Spreadsheets (XLSX, XLS and CSV) become one table per sheet.
- PDFs are read page by page. A page with a usable text layer is kept as it is. A scanned page goes to the OCR model on the AI tab; on its last try it goes to Tesseract and then to the second vision model. A damaged PDF gets a repair pass before it is called damaged. A failure resumes at the page that failed, never at page 1.
- Photos are read and described, and keep their own date, camera and place. Photos of one multi-page document are grouped once the matter has had no new photos for 10 minutes, into one PDF with the photos as its pages; the photos stay linked as its sources. When grouping keeps failing, each photo is filed on its own.
- Audio gets a transcript with timestamps, checked for gaps. Video is read in 2-minute stretches and written up as an overview, a timeline, the key moments and any gaps. The transcript and the write-up are saved as PDFs next to the recording.
- Anything else is flagged as unsupported and stays available.

Every processed file gets a Markdown copy, kept for good next to the original with the same name and the .md extension. Search and modules read it. Then Doc Tender labels the file (what it is, its date, a summary and the key names, dates, amounts and case numbers, each cited to its page or timestamp) and picks one category. The file stays in the folder it arrived in; the category is recorded on it. A category never sets a deadline or sends anything.

### How a category is picked
Two rules come first: a Zoom recording is a call or meeting, and an email from courts.mo.gov is a court notice. Everything else goes to the category model that ships with Togavsu. It reads the file's name and its first 6,000 characters and picks from the firm's categories. When it's at least 0.955 sure (Category Model Confidence on the Doc Tender tab), its pick stands. Below that, the categorizing model on the AI tab decides. If it slips, see [Retraining the category model](/help/topics/doc-tender-category-model).

### How names are made
Each file gets one name from the naming pattern, by default client last name, matter number, what it is and the document's own date, lowercase with hyphens: smith-2026-0042-motion-to-withdraw-2026-10-15.docx. The date is left off when the document has none. A clash in the same matter adds -2, -3. Status never goes in a name. Doc Tender names a file once; a name, category, matter or grouping a person sets is locked and Doc Tender never changes it.

### The review queue and how to clear it
Only exceptions reach the queue: a file it can't match to a matter, or that looks like it belongs to another; a label, category or extraction that still failed after its retries; a password-protected, damaged or unsupported file; or a provider down for an hour. A label or category Doc Tender settles is published without a stop in the queue. Each file with an open item carries a **Needs attention** badge in file lists and on its page. Admins and attorneys can press **Process with Doc Tender** or **Re-run** there.

One email at 7:00 a.m. firm time lists every file that needs attention, day after day until each one clears. No email goes out on a day with nothing open. If that email hasn't gone out for 26 hours, admins see a banner on the home page. The sidebar's Doc Tender entry shows the live count of open items you can see. Every file in the queue stays listed, viewable and downloadable with its flag.

Open an item with **Review**. It shows the file, what's wrong and Doc Tender's best answer. Clear it with **Accept** (take the best answer), **Correct** (give the right name, category or grouping), **Assign matter**, **Retry** (run the failed step again) or **Keep as is** (the file stays as it is with its flag). Doc Tender never moves a file between matters on its own.

### Where its settings live
The Doc Tender tab ([Administrative > Doc Tender](/admin/doc-tender), admins only) holds the naming pattern, the categories, the category model's confidence and address, the training file for retraining it, the quiet time before photos group, the retry schedule, who gets review emails, the time of the daily email and spend by day, matter and file type. Its models are on the AI tab. The Files tab on a matter shows each file's Doc Tender status.

## Doc Tender review item {#doc-tender-item}
<!-- template: doctender/item.html | path: /doc-tender/review/{exception_id} | where: Sidebar > Documents > Doc Tender > Review | keywords: accept, correct, assign matter, retry, keep as is, best answer, prompt injection -->
One review queue item: the file, what's wrong, any other flags on it, and Doc Tender's best answer. Choose Accept, Correct, Assign matter, Retry or Keep as is and save; the file stays downloadable the whole time. Text that tried to instruct an AI model is quoted here only and never followed. See [Doc Tender](/help/topics/doc-tender) for what each exception means.

## Retraining the category model {#doc-tender-category-model}
<!-- path: /admin/doc-tender | where: Administrative > Doc Tender > Categories | keywords: category model, laya, retrain, training file, graphics card, gpu, report, roll back -->
The category model picks a category from the firm's list and says how sure it is. It writes nothing. Retrain it when it slips: staff keep fixing categories by hand, or the same kind of document lands in the wrong place week after week. Each category a person set counts three times in training.

You need admin access, a terminal on the computer that runs Togavsu, opened in the Togavsu folder (the one with compose.yaml), and at least 50 categorized documents. The trainer stops if it has fewer. It knows the categories Togavsu ships with; documents in a category your firm added are skipped, and the categorizing model on the AI tab keeps deciding those.

### 1. Download the training file
On [Administrative > Doc Tender](/admin/doc-tender), under Categories, choose **Download training file**. Save it as category-training.jsonl in the laya-models folder inside the Togavsu folder. It holds the text of every categorized document you can open. Keep it on firm equipment and delete it once you're done.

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

The next document uses it. Files already categorized keep their category. To go back to the model that came with Togavsu, delete that line from .env and run `docker compose up -d laya` again.

### With a graphics card
The standard build runs on the processor. With an NVIDIA card (the NVIDIA Container Toolkit on Linux, or GPU support for WSL 2 in Docker Desktop on Windows), put `-f compose.yaml -f deploy/laya/compose.gpu.yaml` after `docker compose` in every command above, and build once with:

`docker compose -f compose.yaml -f deploy/laya/compose.gpu.yaml up -d --build laya`
