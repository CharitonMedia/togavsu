// Package courtcal proposes hearings and deadlines from a scheduling order or a
// court notice and keeps them in a review queue until an authorized person accepts,
// declines, or defers them. Accepted rows are written through the calendar service
// as that person. Nothing is placed on the calendar before that decision.
package courtcal
